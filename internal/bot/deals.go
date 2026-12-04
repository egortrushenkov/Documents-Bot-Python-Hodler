package bot

import (
	"archive/zip"
	"database/sql"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	tg "github.com/go-telegram/bot"

	"hodler-doc-bot/internal/cleanup"
	"hodler-doc-bot/internal/docgen"
	"hodler-doc-bot/internal/profit"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

var actLabels = map[string]string{
	"sell":    "📤 Продажа ВА клиенту",
	"buy":     "📥 Покупка ВА у клиента",
	"invoice": "🧾 Счёт-заявка",
}

func editPlain(chatID int64, msgID int, text string) *tg.EditMessageTextParams {
	return &tg.EditMessageTextParams{ChatID: chatID, MessageID: msgID, Text: text}
}

func dealCardText(d *storage.Deal, signed int) string {
	label := actLabels[d.ActType]
	if label == "" {
		label = escape(d.ActType)
	}
	or := func(s string) string {
		if s == "" {
			return "—"
		}
		return escape(s)
	}
	lines := []string{
		fmt.Sprintf("<b>%s №%s</b>", label, or(d.DealNumber)),
		fmt.Sprintf("<b>Дата:</b> %s   <b>Исполнение:</b> %s", or(d.DealDate), or(d.ExecutionDate)),
		fmt.Sprintf("<b>Клиент:</b> %s (%s)", or(d.ClientName), escape(d.ClientResident)),
		"",
		fmt.Sprintf("<b>Актив:</b> %s (%s)", or(d.VAType), or(d.Network)),
		"<b>Сумма ВА:</b> " + util.RU(d.VAAmount, 2),
		fmt.Sprintf("<b>Сумма %s:</b> %s", escape(d.FiatCurrency), util.RUAmount(d.FiatAmount)),
		fmt.Sprintf("<b>Курс:</b> %s   <b>КВВО:</b> %s", or(d.ExchangeRate), or(d.KVVO)),
	}
	if txs := storage.ParseTxs(d.Transactions); len(txs) > 1 {
		lines = append(lines, fmt.Sprintf("<b>Транзакций:</b> %d", len(txs)))
	}
	lines = append(lines, "", progressText(d))
	if profit.Profitable(d) {
		lines = append(lines, "", profitLines(d))
	}
	meta := []string{}
	if d.Version > 1 {
		meta = append(meta, fmt.Sprintf("версия %d", d.Version))
	}
	if d.CreatedBy != "" {
		meta = append(meta, "создал "+escape(d.CreatedBy))
	}
	if len(meta) > 0 {
		lines = append(lines, "<i>"+strings.Join(meta, " · ")+"</i>")
	}
	lines = append(lines, "", fmt.Sprintf("<b>Подписанных документов:</b> %d", signed))
	return strings.Join(lines, "\n")
}

func (a *App) showDealsMenu(c *Ctx) {
	c.Reply("🗂 <b>Журнал сделок</b>\n\nВсе сгенерированные акты сохраняются здесь. "+
		"Документы хранятся в Telegram и доступны в любой момент.", dealsMenuKB())
}

// dealsPeriodFromInput — первая дата периода (ДД.ММ.ГГГГ).
func (a *App) dealsPeriodFromInput(c *Ctx, text string) {
	day, err := time.Parse("02.01.2006", strings.TrimSpace(text))
	if err != nil {
		c.SendPlain("❌ Формат: ДД.ММ.ГГГГ — например, 01.11.2026", nil)
		return
	}
	c.s.Data["period_from_iso"] = day.Format("2006-01-02")
	c.s.Data["period_from_ru"] = day.Format("02.01.2006")
	c.s.State = stDealsPeriodTo
	c.SendPlain("Введите конечную дату (ДД.ММ.ГГГГ):", nil)
}

// dealsPeriodToInput — вторая дата периода и список сделок.
func (a *App) dealsPeriodToInput(c *Ctx, text string) {
	to, err := time.Parse("02.01.2006", strings.TrimSpace(text))
	if err != nil {
		c.SendPlain("❌ Формат: ДД.ММ.ГГГГ — например, 30.11.2026", nil)
		return
	}
	fromISO := c.s.Data["period_from_iso"]
	fromRU := c.s.Data["period_from_ru"]
	toISO := to.Format("2006-01-02")
	if toISO < fromISO {
		c.SendPlain("❌ Конечная дата раньше начальной.", nil)
		return
	}
	toRU := to.Format("02.01.2006")
	c.s.Clear()
	deals, err := a.st.DealsByPeriod(c, fromISO, toISO, 100)
	if err != nil {
		c.fail(err)
		return
	}
	if len(deals) == 0 {
		c.SendPlain(fmt.Sprintf("За период %s – %s сделок нет.", fromRU, toRU), backToMainKB())
		return
	}
	c.Send(fmt.Sprintf("📅 <b>Сделки за %s – %s</b> (%d):", fromRU, toRU, len(deals)), dealsListKB(deals))
}

func (a *App) dealsCallback(c *Ctx, head, rest string) {
	id, _ := parseID(rest)
	switch head {
	case "deals":
		switch rest {
		case "menu":
			c.s.Clear()
			a.showDealsMenu(c)
		case "open":
			deals, err := a.st.DealsInProgress(c, 30)
			if err != nil {
				c.fail(err)
				return
			}
			if len(deals) == 0 {
				c.Answer("Все сделки завершены", true)
				return
			}
			c.Edit("⏳ <b>Сделки в работе</b>\n🧾 ждёт счёта · 💰 ждёт оплаты · 💸 ждёт USDT · 📄 ждёт акта", dealsListKB(deals))
		case "recent":
			deals, err := a.st.RecentDeals(c, 10, 0)
			if err != nil {
				c.fail(err)
				return
			}
			if len(deals) == 0 {
				c.Answer("Журнал пока пуст", true)
				return
			}
			c.Edit("🕐 <b>Последние сделки:</b>", dealsListKB(deals))
		case "period":
			c.s.Clear()
			c.s.State = stDealsPeriodFrom
			c.EditPlain("📅 Сделки за период\n\nВведите начальную дату (ДД.ММ.ГГГГ):", nil)
		case "closeacts":
			deals, err := a.st.DealsAwaitingAct(c, "")
			if err != nil {
				c.fail(err)
				return
			}
			if len(deals) == 0 {
				c.Answer("Все сделки уже закрыты", true)
				return
			}
			c.Edit(fmt.Sprintf("✅ <b>Закрыть «ждёт акта»</b>\n\n"+
				"Таких сделок: <b>%d</b>. Проставлю дату акта = дате сделки — "+
				"они уйдут из «В работе» и попадут в отчёт ФН.\n"+
				"Прикреплённые подписанные документы не затрагиваются.", len(deals)),
				ikb(row(btn("✅ Закрыть все", "deals:closeacts_yes"),
					btn("❌ Отмена", "deals:menu"))))
		case "closeacts_yes":
			n, err := a.st.CloseDealsAwaitingAct(c, "")
			if err != nil {
				c.fail(err)
				return
			}
			c.Edit(fmt.Sprintf("✅ Закрыто сделок: <b>%d</b>.\n\n"+
				"Они больше не в «В работе» и попадут в отчёт ФН (проверьте отчёт за месяц).", n),
				ikb(row(btn("🗂 К журналу", "deals:menu"))))
		case "by_company":
			cs, err := a.st.Companies(c)
			if err != nil {
				c.fail(err)
				return
			}
			if len(cs) == 0 {
				c.Answer("Нет компаний", true)
				return
			}
			c.EditPlain("Выберите клиента:", companyPickKB(cs, "deals_c", "deals:menu"))
		}

	case "deals_c":
		deals, err := a.st.RecentDeals(c, 10, id)
		if err != nil {
			c.fail(err)
			return
		}
		if len(deals) == 0 {
			c.Answer("По этому клиенту сделок нет", true)
			return
		}
		c.Edit("🏢 <b>Сделки клиента "+escape(deals[0].ClientName)+":</b>", dealsListKB(deals))

	case "deal":
		c.s.Clear()
		a.showDealCard(c, id)

	case "deal_docs":
		d, err := a.st.Deal(c, id)
		if err != nil || d == nil {
			c.Answer("Сделка не найдена", true)
			return
		}
		sent := false
		for _, f := range [][2]string{{d.InvoiceDocxFileID, d.InvoiceDocxName}, {d.InvoicePDFFileID, d.InvoicePDFName},
			{d.DocxFileID, d.DocxName}, {d.PDFFileID, d.PDFName}} {
			if f[0] != "" && c.SendFileID(f[0], f[1]) == nil {
				sent = true
			}
		}
		if sent {
			c.Answer("📄 Отправлено", false)
		} else {
			c.Answer("Файлы недоступны", true)
		}

	case "deal_signed":
		docs, err := a.st.SignedDocsByDeal(c, id)
		if err != nil {
			c.fail(err)
			return
		}
		if len(docs) == 0 {
			c.Answer("Подписанных документов нет", true)
			return
		}
		c.Answer("📥 Отправляю...", false)
		for _, doc := range docs {
			if c.SendFileID(doc.FileID, doc.FileName) != nil {
				// file_id фото нельзя отправить как документ
				if c.SendPhotoID(doc.FileID, doc.FileName) != nil {
					name := doc.FileName
					if name == "" {
						name = "файл"
					}
					c.Send("⚠️ Не удалось отправить "+escape(name), nil)
				}
			}
		}

	case "deal_del":
		c.EditPlain("⚠️ Удалить сделку из журнала?\n"+
			"Записи о подписанных документах этой сделки тоже удалятся "+
			"(сами файлы в чатах Telegram останутся).", confirmDealDeleteKB(id))

	case "deal_del_yes":
		if d, _ := a.st.Deal(c, id); d != nil {
			a.refreshDealNotify(id, fmt.Sprintf("🗑 Сделка №%s удалена из журнала%s", escape(d.DealNumber), by(c.userName)))
		}
		if err := a.st.DeleteDeal(c, id); err != nil {
			c.fail(err)
			return
		}
		c.Answer("🗑 Удалено", true)
		a.showDealsMenu(c)

	case "deal_attach":
		d, err := a.st.Deal(c, id)
		if err != nil || d == nil {
			c.Answer("Сделка не найдена", true)
			return
		}
		c.s.Clear()
		c.s.State = stSignedWaiting
		c.s.Data["attach_deal_id"] = rest
		if d.CompanyID.Valid {
			c.s.Data["attach_company_id"] = fmt.Sprint(d.CompanyID.Int64)
		}
		c.s.Data["attach_count"] = "0"
		c.Send("📎 <b>Подписанные документы к сделке №"+escape(d.DealNumber)+"</b>\n\n"+
			"Пришлите файлы (PDF, DOCX, скан) — можно несколько подряд.\n"+
			"Когда закончите, нажмите «Готово».", signedDoneKB())

	case "signed":
		if rest != "done" || c.s.State != stSignedWaiting {
			return
		}
		count := c.s.Data["attach_count"]
		c.s.Clear()
		c.EditPlain("📎 Готово: прикреплено документов — "+count+".", backToMainKB())

	case "arch":
		if rest == "menu" {
			cs, err := a.st.Companies(c)
			if err != nil {
				c.fail(err)
				return
			}
			if len(cs) == 0 {
				c.Answer("Нет компаний", true)
				return
			}
			c.Edit("📦 <b>Архив подписанных документов</b>\n\nВыберите клиента — "+
				"бот соберёт все его подписанные документы в ZIP:", companyPickKB(cs, "arch", "deals:menu"))
			return
		}
		a.buildArchive(c, id)
	}
}

func (a *App) showDealCard(c *Ctx, id int64) {
	d, err := a.st.Deal(c, id)
	if err != nil {
		c.fail(err)
		return
	}
	if d == nil {
		c.Answer("Сделка не найдена", true)
		return
	}
	signed, err := a.st.CountSignedDocs(c, id)
	if err != nil {
		c.fail(err)
		return
	}
	c.Edit(dealCardText(d, signed), dealCardKB2(d, d.DocxFileID != "" || d.InvoiceDocxFileID != "", signed))
}

// signedInput — приём файлов подписанных актов (в БД — только file_id).
func (a *App) signedInput(c *Ctx) {
	var fileID, name string
	switch {
	case c.msg.Document != nil:
		fileID, name = c.msg.Document.FileID, c.msg.Document.FileName
		if name == "" {
			name = "document"
		}
	case len(c.msg.Photo) > 0:
		fileID = c.msg.Photo[len(c.msg.Photo)-1].FileID
		name = fmt.Sprintf("scan_deal_%s.jpg", c.s.Data["attach_deal_id"])
	default:
		c.SendPlain("Пришлите файл документом или фото, либо нажмите «Готово».", signedDoneKB())
		return
	}
	nullID := func(s string) sql.NullInt64 {
		if n, ok := parseID(s); ok {
			return sql.NullInt64{Int64: n, Valid: true}
		}
		return sql.NullInt64{}
	}
	if err := a.st.AddSignedDoc(c, nullID(c.s.Data["attach_company_id"]), nullID(c.s.Data["attach_deal_id"]),
		fileID, name); err != nil {
		c.fail(err)
		return
	}
	n := 0
	fmt.Sscan(c.s.Data["attach_count"], &n)
	n++
	c.s.Data["attach_count"] = fmt.Sprint(n)
	what := "Сохранено"
	if c.msg.Document == nil {
		what = "Скан сохранён"
	}
	c.SendPlain(fmt.Sprintf("✅ %s (%d шт.). Ещё файл или «Готово».", what, n), signedDoneKB())
}

// buildArchive собирает подписанные документы клиента в ZIP.
func (a *App) buildArchive(c *Ctx, companyID int64) {
	co, err := a.st.Company(c, companyID)
	if err != nil || co == nil {
		c.Answer("Компания не найдена", true)
		return
	}
	docs, err := a.st.SignedDocsByCompany(c, companyID)
	if err != nil {
		c.fail(err)
		return
	}
	if len(docs) == 0 {
		c.Answer("У клиента нет подписанных документов", true)
		return
	}
	c.Answer("⏳ Собираю архив...", false)
	status := c.SendPlain(fmt.Sprintf("⏳ Скачиваю %d файлов из Telegram...", len(docs)), nil)
	defer func() {
		if status != nil {
			c.Delete(status.ID)
		}
	}()

	if err := os.MkdirAll(a.cfg.OutputDir, 0o755); err != nil {
		c.fail(err)
		return
	}
	// случайный суффикс: параллельные запросы не затирают файлы друг друга
	tmpDir, err := os.MkdirTemp(a.cfg.OutputDir, fmt.Sprintf("signed_%d_", companyID))
	if err != nil {
		c.fail(err)
		return
	}
	defer os.RemoveAll(tmpDir)

	type item struct{ path, name string }
	var files []item
	used := map[string]bool{}
	failed := 0
	for i, doc := range docs {
		tmp := filepath.Join(tmpDir, fmt.Sprintf("f_%d", i+1))
		if err := c.Download(doc.FileID, tmp); err != nil {
			failed++
			continue
		}
		name := doc.FileName
		if name == "" {
			name = fmt.Sprintf("document_%d", i+1)
		}
		name = filepath.Base(name)
		ext := filepath.Ext(name)
		base := strings.TrimSuffix(name, ext)
		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%s_%d%s", base, n, ext)
		}
		used[name] = true
		files = append(files, item{tmp, name})
	}
	if len(files) == 0 {
		c.SendPlain("❌ Не удалось скачать ни одного файла из Telegram.", nil)
		return
	}
	zipPath := filepath.Join(tmpDir, "archive.zip")
	if err := writeZip(zipPath, func(add func(path, name string) error) error {
		for _, f := range files {
			if err := add(f.path, f.name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		c.fail(err)
		return
	}
	note := ""
	if failed > 0 {
		note = fmt.Sprintf("\n⚠️ Не удалось скачать: %d", failed)
	}
	short := util.SafeNamePart(co.ShortName, 20, "client")
	if _, err := c.SendFile(zipPath, "Подписанные_"+short+".zip",
		fmt.Sprintf("📦 %s: %d документ(ов)%s", co.ShortName, len(files), note), false); err != nil {
		c.fail(err)
	}
	cleanup.TryRemove(zipPath)
}

func writeZip(path string, fill func(add func(path, name string) error) error) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	err = fill(func(src, name string) error {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Flags: 0x800})
		if err != nil {
			return err
		}
		_, err = io.Copy(w, in)
		return err
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// ─── Переделка, отмена, восстановление, откупка из карточки сделки ────────────

func (a *App) dealExtraCallback(c *Ctx, rest string) {
	action, idStr, _ := strings.Cut(rest, ":")
	id, _ := parseID(idStr)
	d, err := a.st.Deal(c, id)
	if err != nil || d == nil {
		c.Answer("Сделка не найдена", true)
		return
	}
	switch action {
	case "edit":
		a.startDealEdit(c, d)
	case "cancel":
		text := fmt.Sprintf("⚠️ Отменить сделку №%s (%s)?\n\nОна останется в журнале с пометкой «отменена», "+
			"но пропадёт из отчётов и остатков. Руководители получат уведомление. Восстановить можно в любой момент.",
			d.DealNumber, d.ClientName)
		rows := []kbRow{}
		if d.BuybackID.Valid && d.BuyRate > 0 { // сделка закрыта активной откупкой
			others, _ := a.st.DealsOfBuyback(c, d.BuybackID.Int64)
			text += fmt.Sprintf("\n\n🔁 Сделка закрыта откупкой №%d. Если отменить только сделку, откупка останется: "+
				"купленные USDT и переведённые поставщику ₽ по-прежнему будут в остатках.", d.BuybackID.Int64)
			if len(others) <= 1 {
				rows = append(rows, row(btn("✅ Отменить сделку и откупку", "dealx:cancelboth:"+idStr)))
			} else {
				text += fmt.Sprintf(" В этой откупке ещё %d сд. — её можно поправить в карточке откупки.", len(others)-1)
			}
			rows = append(rows, row(btn("✅ Отменить только сделку", "dealx:cancelyes:"+idStr)))
		} else {
			rows = append(rows, row(btn("✅ Да, отменить", "dealx:cancelyes:"+idStr)))
		}
		rows = append(rows, row(btn("❌ Нет", "deal:"+idStr)))
		c.EditPlain(text, ikb(rows...))
	case "cancelyes", "restore", "cancelboth":
		before, _ := a.treasury(c)
		status, msg := "cancelled", "❌ Сделка №%s отменена"
		if action == "restore" {
			status, msg = "active", "↩️ Сделка №%s восстановлена"
		}
		if err := a.st.SetDealStatus(c, id, status); err != nil {
			c.fail(err)
			return
		}
		if action == "cancelboth" && d.BuybackID.Valid {
			bbID := d.BuybackID.Int64
			if err := a.st.SetBuybackStatus(c, bbID, "cancelled"); err != nil {
				c.fail(err)
				return
			}
			msg = "❌ Сделка №%s отменена вместе с откупкой"
			a.refreshBuybackNotify(bbID, fmt.Sprintf("❌ Откупка №%d отменена вместе со сделкой №%s%s", bbID, escape(d.DealNumber), by(c.userName)))
		} else if d.BuybackID.Valid { // баланс откупки изменился
			a.refreshBuybackNotify(d.BuybackID.Int64, "")
		}
		a.refreshDealNotify(id, fmt.Sprintf(msg, escape(d.DealNumber))+by(c.userName))
		after, _ := a.treasury(c)
		a.showDealCardMsg(c, id, treasuryDelta(before, after, d)+"\n\n")
	case "bb":
		var rows []kbRow
		rows = append(rows, row(btn("➕ Новая откупка для этой сделки", "dealx:bbnew:"+idStr)))
		list, _ := a.st.RecentBuybacks(c, 8)
		for _, b := range list {
			if b.Cancelled() {
				continue
			}
			rows = append(rows, row(btn(util.TruncRunes(fmt.Sprintf("🔗 В откупку №%d · %s · %s по %s", b.ID, b.BuyDate,
				profit.ShortName(b.SupplierName), util.RU(b.Rate, 2)), 60), fmt.Sprintf("dealx:bblink:%d:%d", id, b.ID))))
		}
		rows = append(rows, row(btn("◀️ Назад", "deal:"+idStr)))
		c.EditPlain("Закрыть сделку №"+d.DealNumber+" откупкой:", ikb(rows...))
	case "bbnew":
		c.s.Clear()
		setSel(c, []int64{id})
		a.showSelect(c)
	}
	if bbIDStr, ok := strings.CutPrefix(rest, "bblink:"+idStr+":"); ok && action == "bblink" {
		bbID, _ := parseID(bbIDStr)
		if err := a.st.LinkDealsToBuyback(c, bbID, id); err != nil {
			c.fail(err)
			return
		}
		a.refreshDealNotify(id, "")
		a.refreshBuybackNotify(bbID, fmt.Sprintf("➕ К откупке №%d добавлена сделка №%s %s", bbID, escape(d.DealNumber), by(c.userName)))
		a.showDealCard(c, id)
	}
}

// startDealEdit загружает сделку в черновик акта и открывает подтверждение
// с меню правки; «Генерировать» перезапишет сделку и документы.
func (a *App) startDealEdit(c *Ctx, d *storage.Deal) {
	if !d.CompanyID.Valid {
		c.Answer("У сделки нет клиента в базе — переделать нельзя", true)
		return
	}
	co, _ := a.st.Company(c, d.CompanyID.Int64)
	if co == nil {
		c.Answer("Клиент удалён из базы — переделать нельзя", true)
		return
	}
	txs := storage.ParseTxs(d.Transactions)
	fields := map[string]string{
		"act_type": d.ActType, "company_id": fmt.Sprint(d.CompanyID.Int64), "deal_number": d.DealNumber,
		"deal_date": d.DealDate, "execution_date": d.ExecutionDate, "va_type": d.VAType, "network": d.Network,
		"va_amount": util.Num(d.VAAmount), "fiat_amount": util.Num(d.FiatAmount), "exchange_rate": d.ExchangeRate,
		"kvvo": d.KVVO, "client_wallet": d.ClientWallet, "operator_wallet": d.OperatorWallet,
		"commission_fiat": d.CommissionFiat, "commission_va": d.CommissionVA,
		"editing_deal_id": fmt.Sprint(d.ID),
	}
	if d.ClientBankID.Valid {
		fields["cl_bank_id"] = fmt.Sprint(d.ClientBankID.Int64)
	}
	if d.OperatorBankID.Valid {
		fields["op_bank_id"] = fmt.Sprint(d.OperatorBankID.Int64)
	}
	if len(txs) == 1 {
		fields["tx_hash"] = txs[0].TxHash
		txs[0].VAAmount = fields["va_amount"]
	}
	c.s.Clear()
	c.s.Act = &docgen.Draft{Fields: fields, Txs: txs}
	a.showConfirm(c)
}

// treasuryDelta — как изменились остатки после отмены/восстановления.
func treasuryDelta(before, after profit.Treasury, d *storage.Deal) string {
	du, dr := after.USDT-before.USDT, after.Rub-before.Rub
	if math.Abs(du) < 0.005 && math.Abs(dr) < 0.005 {
		switch {
		case before.FromISO != "" && d.DealDateISO != "" && d.DealDateISO < before.FromISO:
			return fmt.Sprintf("💰 Остатки не изменились: сделка от %s — раньше начала учёта остатков (%s).",
				escape(d.DealDate), isoToRU(before.FromISO))
		case d.PaidAt == "" && d.USDTAt == "":
			return "💰 Остатки не изменились: по сделке ещё не было оплаты и выплаты USDT."
		}
		return "💰 Остатки не изменились."
	}
	return fmt.Sprintf("💰 Остатки: USDT %s → %s (%s) · ₽ %s → %s (%s)",
		util.RU(before.USDT, 2), util.RU(after.USDT, 2), signed(du, ""), util.RU(before.Rub, 2), util.RU(after.Rub, 2), signed(dr, ""))
}

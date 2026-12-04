package bot

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"hodler-doc-bot/internal/exchange"
	"hodler-doc-bot/internal/nbkr"
	"hodler-doc-bot/internal/report"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

func (a *App) showReportMonths(c *Ctx) {
	months, err := a.st.DealMonths(c)
	if err != nil {
		c.fail(err)
		return
	}
	if len(months) == 0 {
		c.Reply("📊 <b>Отчёт ФН</b>\n\nВ журнале пока нет сделок — "+
			"создайте первый акт, и он попадёт в отчёт автоматически.", backToMainKB())
		return
	}
	c.Reply("📊 <b>Отчёт ФН</b>\n\nВыберите месяц для выгрузки:", reportMonthsKB(months, report.MonthLabel))
}

func (a *App) reportCallback(c *Ctx, head, rest string) {
	switch head {
	case "report":
		switch {
		case rest == "menu":
			c.s.Clear()
			a.showReportMonths(c)
		case strings.HasPrefix(rest, "plain:"):
			settings, err := a.st.Settings(c)
			if err != nil {
				c.fail(err)
				return
			}
			month := strings.TrimPrefix(rest, "plain:")
			c.s.Clear()
			c.s.State = stReportRate
			c.s.Data["report_month"] = month
			c.Edit("📅 Месяц: <b>"+escape(report.MonthLabel(month))+"</b>\n\n"+
				"Курсы НБКР (₽→сом по дням) бот подтянет с сайта НБКР автоматически.\n"+
				"<b>Запасной курс</b> — на случай, если сайт НБКР недоступен:\n"+
				"Введите курс (например: 1.0657):", reportRateKB(settings["kgs_rate"]))
		case strings.HasPrefix(rest, "token:"):
			month := strings.TrimPrefix(rest, "token:")
			c.s.Clear()
			c.s.State = stReportToken
			c.s.Data["report_month"] = month
			c.Edit("🔑 <b>Отчёт ФН с админкой</b> за "+escape(report.MonthLabel(month))+"\n\n"+
				"Отправьте <b>активный Bearer token</b> админки биржи — бот подтянет "+
				"завершённые конвертации за месяц (физлица: пополнения ₽ → «Покупка», "+
				"продажи ВА → «Продажа») и соберёт отчёт.\n\n"+
				"Токен используется один раз и не сохраняется.",
				ikb(row(btn("📄 Без админки", "report:plain:"+month)), row(btn("◀️ Назад", "report:menu"))))
		}
	case "report_month":
		c.s.Clear()
		c.s.Data["report_month"] = rest
		c.Edit("📊 <b>Отчёт ФН за "+escape(report.MonthLabel(rest))+"</b>\n\n"+
			"Выберите вариант:\n"+
			"• <b>без админки</b> — отчёт из данных бота (сделки + откупки);\n"+
			"• <b>с админкой</b> — бот запросит Bearer token и добавит в отчёт "+
			"конвертации биржи (физлица, курсы из конвертаций).",
			ikb(
				row(btn("📄 Без админки", "report:plain:"+rest)),
				row(btn("🔑 С админкой (токен)", "report:token:"+rest)),
				row(btn("◀️ Назад", "report:menu")),
			))
	case "report_rate":
		if c.s.State != stReportRate {
			return
		}
		c.Answer("", false)
		switch rest {
		case "saved":
			settings, err := a.st.Settings(c)
			if err != nil {
				c.fail(err)
				return
			}
			a.generateReport(c, util.ToFloat(settings["kgs_rate"]))
		case "skip":
			a.generateReport(c, 0)
		}
	}
}

func (a *App) reportRateInput(c *Ctx, text string) {
	rate := util.ToFloat(text)
	if rate <= 0 {
		c.Send("❌ Введите число, например: 1.2072", nil)
		return
	}
	if err := a.st.SetSetting(c, "kgs_rate", util.PyFloat(rate)); err != nil { // запомним на следующий раз
		c.fail(err)
		return
	}
	a.generateReport(c, rate)
}

// reportTokenInput — приняли Bearer token: тянем биржу и собираем отчёт.
func (a *App) reportTokenInput(c *Ctx, text string) {
	month := c.s.Data["report_month"]
	token := strings.TrimSpace(text)
	if len(token) < 40 || strings.Count(token, ".") < 2 {
		c.SendPlain("❌ Это не похоже на Bearer token. Пришлите токен из админки "+
			"(длинная строка из трёх частей через точки) или выберите «Без админки».", nil)
		return
	}
	c.s.Clear()
	c.SendPlain("⏳ Запрашиваю конвертации за "+report.MonthLabel(month)+" с админки биржи...", nil)
	buy, sell, err := exchange.Build(c, token, month, nil)
	if err != nil {
		slog.Warn("данные биржи не получены", "err", err)
		c.SendPlain("⚠️ Не удалось получить данные биржи: "+err.Error()+"\n\n"+
			"Можно собрать отчёт без админки — только из данных бота.",
			ikb(row(btn("📄 Отчёт без админки", "report:plain:"+month)),
				row(btn("🏠 Главное меню", "menu:main"))))
		return
	}
	extraBuy := make([]report.ExtraRow, 0, len(buy))
	for _, r := range buy {
		extraBuy = append(extraBuy, report.ExtraRow{Date: r.Date, Name: r.Name, Resident: r.Resident,
			VAType: r.VAType, Rate: r.Rate, Rub: r.Rub, USDT: r.USDT, Wallet: ""})
	}
	extraSale := make([]report.ExtraRow, 0, len(sell))
	for _, r := range sell {
		extraSale = append(extraSale, report.ExtraRow{Date: r.Date, Name: r.Name, Resident: r.Resident,
			VAType: r.VAType, Rate: r.Rate, Rub: r.Rub, USDT: r.USDT, Wallet: ""})
	}
	a.sendFNReport(c, month, 0, extraBuy, extraSale,
		fmt.Sprintf("Админка: +%d покупок, +%d продаж", len(extraBuy), len(extraSale)))
}

func (a *App) generateReport(c *Ctx, rate float64) {
	month := c.s.Data["report_month"]
	c.s.Clear()
	a.sendFNReport(c, month, rate, nil, nil, "")
}

func (a *App) sendFNReport(c *Ctx, month string, rate float64, extraBuy, extraSale []report.ExtraRow, note string) {
	deals, err := a.st.DealsForMonth(c, month)
	if err != nil {
		c.fail(err)
		return
	}
	var reportable []*storage.Deal
	for _, d := range deals {
		if (d.ActType == "sell" || d.ActType == "buy") && d.Completed() { // в ФН — только завершённые (с актом)
			reportable = append(reportable, d)
		}
	}
	buybacks, err := a.st.BuybacksForReportMonth(c, month)
	if err != nil {
		c.fail(err)
		return
	}
	companies, err := a.st.Companies(c)
	if err != nil {
		c.fail(err)
		return
	}
	settings, err := a.st.Settings(c)
	if err != nil {
		c.fail(err)
		return
	}
	flat := rate
	if flat == 0 {
		flat = util.ToFloat(settings["kgs_rate"])
	}
	// Курсы НБКР: из базы, недостающие — автоматически с сайта НБКР.
	rates, rerr := nbkr.EnsureMonthRates(c, a.st, month)
	if rerr != nil {
		slog.Warn("курсы НБКР не обновлены — отчёт по встроенным курсам", "err", rerr)
	}
	label := report.MonthLabel(month)
	if len(reportable) == 0 && len(buybacks) == 0 && len(extraBuy) == 0 && len(extraSale) == 0 {
		c.SendPlain(fmt.Sprintf("За %s нет завершённых сделок, откупок и данных биржи — отчёт ФН пуст.", label),
			backToMainKB())
		return
	}
	if err := os.MkdirAll(a.cfg.OutputDir, 0o755); err != nil {
		c.fail(err)
		return
	}
	f, err := os.CreateTemp(a.cfg.OutputDir, "fn_report_"+month+"_*.xlsx")
	if err != nil {
		c.fail(err)
		return
	}
	path := f.Name()
	f.Close()
	defer os.Remove(path)
	opts := &report.FNOptions{
		Month:     month,
		Deals:     reportable,
		Buybacks:  buybacks,
		Companies: companies,
		Settings:  settings,
		FlatRate:  flat,
		Rates:     rates.Rub,
		USDRates:  rates.Usd,
		ExtraBuy:  extraBuy,
		ExtraSale: extraSale,
	}
	if err := report.BuildFNReportEtalon(path, opts); err != nil {
		c.fail(err)
		return
	}
	nSell, nBuy := 0, 0
	for _, d := range reportable {
		if d.ActType == "sell" {
			nSell++
		} else {
			nBuy++
		}
	}
	caption := fmt.Sprintf("📊 Отчёт ФН за %s (эталонный, 12 листов)\n"+
		"Продажи клиентам: %d · Покупки у клиентов: %d · Откупки: %d\n"+
		"Курсы НБКР: %s", label, nSell, nBuy, len(buybacks), rates.Source)
	if note != "" {
		caption += "\n" + note
	}
	name := "ФН_" + strings.ReplaceAll(label, " ", "_") + ".xlsx"
	if _, err := c.SendFile(path, filepath.Base(name), caption+"\n📄 XLSX", false); err != nil {
		c.fail(err)
		return
	}
	pdfPath, err := a.pdf.Convert(c, path)
	if err != nil {
		c.SendPlain("⚠️ PDF не создан: "+err.Error(), nil)
		return
	}
	defer os.Remove(pdfPath)
	if _, err := c.SendFile(pdfPath, strings.TrimSuffix(filepath.Base(name), ".xlsx")+".pdf",
		caption+"\n📑 PDF", false); err != nil {
		c.fail(err)
	}
}

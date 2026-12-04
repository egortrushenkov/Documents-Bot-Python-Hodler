package bot

import (
	"fmt"
	"os"
	"strings"
	"time"

	"hodler-doc-bot/internal/report"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

const (
	stRefName    = "ref:name"
	stRefPercent = "ref:percent"
	stRefCoPct   = "ref:copct" // свой процент для клиента
)

func (a *App) showReferrers(c *Ctx, prefix string) {
	refs, err := a.st.Referrers(c)
	if err != nil {
		c.fail(err)
		return
	}
	lines := []string{prefix + "👥 <b>Рефералы</b>\n",
		"Реферал закрепляется за клиентом (🏢 Компании → ✏️ Редактировать → 👥 Реферал).",
		"Вознаграждение = процент × (ЧКД − налог). В проведённых сделках имя и процент сохраняются на момент сделки.",
		"В карточке реферала: расчёт за любой период, выплаты, накопленный долг.\n"}
	var rows []kbRow
	if len(refs) == 0 {
		lines = append(lines, "<i>Пока никого нет.</i>")
	}
	total := 0.0
	for _, r := range refs {
		st, _ := a.refStatement(c, &r, "", "")
		total += st.TotalOwed()
		rows = append(rows, row(btn(util.TruncRunes(fmt.Sprintf("👤 %s — %s%% · к выплате %s", r.Name, util.Fmt2(r.Percent),
			util.RU(st.TotalOwed(), 2)), 60), fmt.Sprintf("ref:view:%d", r.ID))))
	}
	if len(refs) > 0 {
		lines = append(lines, fmt.Sprintf("<b>Всего к выплате рефералам: %s USDT</b>", util.RU(total, 2)))
	}
	rows = append(rows, row(btn("📥 Таблица по рефералам (XLSX)", "ref:table")))
	rows = append(rows, row(btn("➕ Добавить реферала", "ref:add")), row(btn("🏠 Главное меню", "menu:main")))
	c.Reply(strings.Join(lines, "\n"), ikb(rows...))
}

// sendReferralTable — подробная таблица: сводка по рефералам, по компаниям,
// по сделкам и выплатам. month пустой — за всё время.
func (a *App) sendReferralTable(c *Ctx, month string) {
	refs, err := a.st.Referrers(c)
	if err != nil {
		c.fail(err)
		return
	}
	companies, err := a.st.Companies(c)
	if err != nil {
		c.fail(err)
		return
	}
	var deals []*storage.Deal
	fromISO, toISO, title := "", "", "за всё время"
	if month == "" {
		deals, err = a.st.RecentDeals(c, 10000, 0)
	} else {
		deals, err = a.st.DealsForMonth(c, month)
		fromISO = month + "-01"
		if t, perr := time.Parse("2006-01", month); perr == nil {
			toISO = t.AddDate(0, 1, -1).Format("2006-01-02")
		}
		title = report.MonthLabel(month)
	}
	if err != nil {
		c.fail(err)
		return
	}
	payouts, err := a.st.ReferralPayouts(c, fromISO, toISO)
	if err != nil {
		c.fail(err)
		return
	}
	if err := os.MkdirAll(a.cfg.OutputDir, 0o755); err != nil {
		c.fail(err)
		return
	}
	f, err := os.CreateTemp(a.cfg.OutputDir, "referrals_*.xlsx")
	if err != nil {
		c.fail(err)
		return
	}
	path := f.Name()
	f.Close()
	defer os.Remove(path)
	if err := report.BuildReferralReport(path, refs, companies, deals, payouts, title); err != nil {
		c.fail(err)
		return
	}
	suffix := "за всё время"
	if month != "" {
		suffix = report.MonthLabel(month)
	}
	name := "Рефералы_" + strings.ReplaceAll(suffix, " ", "_") + ".xlsx"
	caption := fmt.Sprintf("👥 Таблица по рефералам — %s\nСводка, по компаниям, по сделкам (от новых к старым), выплаты", suffix)
	if _, err := c.SendFile(path, name, caption, false); err != nil {
		c.fail(err)
	}
}

func (a *App) referrerCallback(c *Ctx, head, rest string) {
	parts := strings.Split(rest, ":")
	id := func(i int) int64 {
		if i < len(parts) {
			n, _ := parseID(parts[i])
			return n
		}
		return 0
	}
	if head == "coref" { // выбор реферала для клиента: coref:<companyID>:<referrerID>
		cid, rid := id(0), id(1)
		if err := a.st.SetCompanyReferrer(c, cid, rid); err != nil {
			c.fail(err)
			return
		}
		co, _ := a.st.Company(c, cid)
		if co != nil {
			a.sendCompanyCard(c, co, "✅ Реферал обновлён\n\n")
		}
		return
	}
	if a.refCallback2(c, parts) {
		return
	}
	switch parts[0] {
	case "menu":
		c.s.Clear()
		a.showReferrers(c, "")
	case "table":
		if len(parts) == 1 {
			// выбор периода
			months, err := a.st.DealMonths(c)
			if err != nil {
				c.fail(err)
				return
			}
			var rows []kbRow
			rows = append(rows, row(btn("🗓 За всё время", "ref:table:all")))
			for _, m := range months {
				rows = append(rows, row(btn("📅 "+report.MonthLabel(m), "ref:table:m:"+m)))
			}
			rows = append(rows, row(btn("◀️ Назад", "ref:menu")))
			c.Edit("👥 <b>Таблица по рефералам</b>\n\nВыберите период:", ikb(rows...))
			return
		}
		c.Answer("⏳ Готовлю таблицу...", false)
		switch parts[1] {
		case "all":
			a.sendReferralTable(c, "")
		case "m":
			if len(parts) > 2 {
				a.sendReferralTable(c, parts[2])
			}
		}
	case "add":
		c.s.Clear()
		c.s.State = stRefName
		c.Edit("➕ <b>Новый реферал</b>\n\nВведите имя, как оно будет в отчёте (например: <i>Дима Реферал</i>):", nil)
	case "ename", "epct":
		c.s.Clear()
		c.s.Data["ref_id"] = parts[1]
		if parts[0] == "ename" {
			c.s.State = stRefName
			c.EditPlain("Введите новое имя:", nil)
		} else {
			c.s.State = stRefPercent
			c.EditPlain("Введите процент (например: 20):", nil)
		}
	case "del":
		if err := a.st.DeleteReferrer(c, id(1)); err != nil {
			c.fail(err)
			return
		}
		c.Answer("Удалён", false)
		a.showReferrers(c, "")
	}
}

func (a *App) referrerMessage(c *Ctx, text string) {
	if a.refMessage2(c, text) {
		return
	}
	switch c.s.State {
	case stRefName:
		if rid, ok := parseID(c.s.Data["ref_id"]); ok { // переименование
			r, _ := a.st.Referrer(c, rid)
			if r != nil {
				if err := a.st.UpdateReferrer(c, rid, text, r.Percent); err != nil {
					c.fail(err)
					return
				}
			}
			c.s.Clear()
			a.showReferrerCard(c, rid, "✅ Сохранено\n\n")
			return
		}
		c.s.Data["ref_name"] = text
		c.s.State = stRefPercent
		c.Send("Процент вознаграждения от (ЧКД − налог), например <code>20</code>:", nil)
	case stRefPercent:
		pct, ok := util.ParseFloat(strings.TrimSuffix(text, "%"))
		if !ok || pct < 0 || pct > 100 {
			c.SendPlain("❌ Введите число от 0 до 100", nil)
			return
		}
		var err error
		if rid, ok := parseID(c.s.Data["ref_id"]); ok {
			r, _ := a.st.Referrer(c, rid)
			if r != nil {
				err = a.st.UpdateReferrer(c, rid, r.Name, pct)
			}
		} else {
			_, err = a.st.AddReferrer(c, c.s.Data["ref_name"], pct)
		}
		rid, editing := parseID(c.s.Data["ref_id"])
		c.s.Clear()
		if err != nil {
			c.fail(err)
			return
		}
		if editing {
			a.showReferrerCard(c, rid, "✅ Сохранено\n\n")
			return
		}
		a.showReferrers(c, "✅ Сохранено\n\n")
	case stRefCoPct:
		cid, _ := parseID(c.s.Data["editing_id"])
		var err error
		if text == "-" {
			err = a.st.SetCompanyReferralPercent(c, cid, 0, false)
		} else {
			pct, ok := util.ParseFloat(strings.TrimSuffix(text, "%"))
			if !ok || pct < 0 || pct > 100 {
				c.SendPlain("❌ Введите число от 0 до 100 или - (как у реферала)", nil)
				return
			}
			err = a.st.SetCompanyReferralPercent(c, cid, pct, true)
		}
		c.s.Clear()
		if err != nil {
			c.fail(err)
			return
		}
		if co, _ := a.st.Company(c, cid); co != nil {
			a.sendCompanyCard(c, co, "✅ Поле обновлено!\n\n")
		}
	}
}

// askCompanyReferrer — выбор реферала кнопками для клиента.
func (a *App) askCompanyReferrer(c *Ctx, co *storage.Company) {
	refs, err := a.st.Referrers(c)
	if err != nil {
		c.fail(err)
		return
	}
	var rows []kbRow
	for _, r := range refs {
		mark := "👤"
		if co.ReferrerID.Valid && co.ReferrerID.Int64 == r.ID {
			mark = "✅"
		}
		rows = append(rows, row(btn(fmt.Sprintf("%s %s — %s%%", mark, r.Name, util.Fmt2(r.Percent)), fmt.Sprintf("coref:%d:%d", co.ID, r.ID))))
	}
	rows = append(rows, row(btn("🚫 Без реферала", fmt.Sprintf("coref:%d:0", co.ID))),
		row(btn("➕ Новый реферал", "ref:add")), row(btn("◀️ Назад", fmt.Sprintf("view_company:%d", co.ID))))
	c.Edit("👥 <b>Реферал клиента "+escape(co.ShortName)+"</b>\nВыберите:", ikb(rows...))
}

// companyReferralLine — строка для карточки компании.
func (a *App) companyReferralLine(c *Ctx, co *storage.Company) string {
	name, pct, err := a.st.CompanyReferral(c, co)
	if err != nil || name == "" {
		return "<b>Реферал:</b> —"
	}
	own := ""
	if co.ReferralPercent.Valid {
		own = " (свой процент)"
	}
	return fmt.Sprintf("<b>Реферал:</b> %s, %s%%%s", escape(name), util.Fmt2(pct), own)
}

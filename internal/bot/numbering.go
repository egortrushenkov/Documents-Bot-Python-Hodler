package bot

import (
	"fmt"
	"strconv"
	"strings"

	"hodler-doc-bot/internal/profit"
)

const stNumNext = "num:next"

func profitShort(name string) string { return profit.ShortName(name) }

// warnDuplicateNumber — предупредить, если номер заявки уже есть у другой сделки.
func (a *App) warnDuplicateNumber(c *Ctx) {
	d := c.act()
	if d.Get("standalone") != "" {
		return
	}
	editing, _ := parseID(d.Get("editing_deal_id"))
	deals, err := a.st.DealsByNumber(c, d.Get("deal_number"))
	if err != nil {
		return
	}
	var used []string
	for _, x := range deals {
		if x.ID != editing {
			used = append(used, fmt.Sprintf("%s, %s", profit.ShortName(x.ClientName), x.DealDate))
		}
	}
	if len(used) > 0 {
		c.Send(fmt.Sprintf("⚠️ Номер №%s уже есть: %s. Если это ошибка — исправьте номер в сводке перед созданием.",
			escape(d.Get("deal_number")), escape(strings.Join(used, "; "))), nil)
	}
}

func (a *App) numberingText(c *Ctx) string {
	next, _ := a.st.PeekNextNumber(c)
	text := fmt.Sprintf("🔢 <b>Нумерация заявок</b>\n\nОбщая для всех клиентов: бот предлагает следующий номер после "+
		"самого большого использованного.\n\nСледующий номер: <b>%d</b>", next)
	if last, _ := a.st.LastNumberedDeal(c); last != nil {
		text += fmt.Sprintf("\nПоследняя заявка: №%s — %s, %s", escape(last.DealNumber),
			escape(profit.ShortName(last.ClientName)), escape(last.DealDate))
	}
	return text
}

func (a *App) numberingCallback(c *Ctx, rest string) {
	switch rest {
	case "menu":
		c.s.Clear()
		c.Edit(a.numberingText(c), ikb(
			row(btn("✏️ Задать следующий номер", "num:set")),
			row(btn("◀️ К реквизитам", "menu:settings"))))
	case "set":
		c.s.Clear()
		c.s.State = stNumNext
		next, _ := a.st.PeekNextNumber(c)
		c.Edit(fmt.Sprintf("С какого номера продолжить? Сейчас следующий — <b>%d</b>.\n"+
			"Например, если последняя заявка №799, введите <code>800</code>:", next), nil)
	}
}

func (a *App) numberingMessage(c *Ctx, text string) {
	n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(text), "№")), 10, 64)
	if err != nil || n < 1 {
		c.SendPlain("❌ Введите номер числом, например: 800", nil)
		return
	}
	if err := a.st.SetNextNumber(c, n); err != nil {
		c.fail(err)
		return
	}
	c.s.Clear()
	c.Send("✅ Сохранено.\n\n"+a.numberingText(c), ikb(row(btn("◀️ К реквизитам", "menu:settings"))))
}

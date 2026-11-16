package bot

import (
	"context"
	"testing"
)

// Нумерация общая: после №799 у одного клиента следующий у любого другого — №800.
func TestGlobalNumbering(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.addCompany("Алтынкопрю") // id 1
	h.addCompany("Эвридэй")    // id 2

	// Задать, с какого номера продолжать
	h.click("num:set")
	h.expect(h.text("799"), "Следующий номер: <b>799</b>")

	// Сделка у первого клиента с предложенным номером 799
	h.text(navCreateAct)
	h.click("act_type:sell")
	h.expect(h.click("sel_company:1"), "Использовать №799")
	h.click("skip:deal_number")
	h.click("skip:deal_date")
	h.click("va_type:USDT")
	h.click("network:TRC-20")
	h.text("100")
	h.text("8000")
	h.click("skip:exchange_rate")
	h.click("kvvo:99082")
	h.click("skip:client_wallet")
	h.click("skip:operator_wallet")
	h.click("skip:commission_fiat")
	h.click("skip:commission_va")
	h.click("skip:execution_date")
	h.click("act:generate")

	// У другого клиента — 800, с подсказкой о последней заявке
	h.text(navCreateAct)
	h.click("act_type:sell")
	c := h.click("sel_company:2")
	h.expect(c, "Использовать №800")
	h.expect(c, "последняя — №799, Алтынкопрю")

	// Повторный номер — предупреждение
	h.expect(h.text("799"), "Дата заявки")
	if !h.tg.find("sendMessage", "Номер №799 уже есть: Алтынкопрю") {
		t.Fatal("нет предупреждения о повторном номере")
	}

	// Брошенный черновик номер не сжигает
	if next, _ := h.app.st.PeekNextNumber(ctx); next != 800 {
		t.Fatalf("следующий номер: %d", next)
	}
	h.expect(h.click("menu:settings"), "Следующий номер заявки:</b> 800")
}

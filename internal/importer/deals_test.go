package importer

import (
	"context"
	"testing"
)

const dealsCSV = "../../import_data/deals_early_november_2026.csv"

func TestImportDealsRealCSV(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	res, err := ImportDeals(ctx, st, dealsCSV, false)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Added != 19 || res.Skipped != 0 {
		t.Fatalf("добавлено %d / пропущено %d, ожидалось 19/0", res.Added, res.Skipped)
	}
	if res.CompaniesCreated != 6 {
		t.Fatalf("новых клиентов %d, ожидалось 6", res.CompaniesCreated)
	}
	deals, err := st.DealsForMonth(ctx, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if len(deals) != 19 {
		t.Fatalf("сделок за ноябрь: %d, ожидалось 19", len(deals))
	}
	var rub float64
	withINN := 0
	for _, d := range deals {
		rub += d.FiatAmount
		if !d.Completed() {
			t.Fatalf("сделка %s не завершена", d.DealDate)
		}
		if d.ClientINN != "" {
			withINN++
		}
	}
	// у ИКСХАБ и Интернешенл Эдукейшен ИНН нет в источнике — в базе он
	// подтянется из карточки компании, если она уже заведена
	if withINN < 15 {
		t.Fatalf("сделок с ИНН: %d из %d", withINN, len(deals))
	}
	if rub < 202812000-1 || rub > 202812000+1 {
		t.Fatalf("сумма RUB: %.2f, ожидалось 202 812 000", rub)
	}
	txs := ""
	for _, d := range deals {
		txs += d.Transactions
	}
	if len(txs) < 100 {
		t.Fatalf("в сделках нет хэшей: %q", txs[:min(100, len(txs))])
	}

	// повторный импорт — всё дубли
	res2, err := ImportDeals(ctx, st, dealsCSV, false)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Added != 0 || res2.Skipped != 19 {
		t.Fatalf("повтор: добавлено %d / пропущено %d, ожидалось 0/19", res2.Added, res2.Skipped)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

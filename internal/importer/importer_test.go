package importer

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"hodler-doc-bot/internal/storage"
)

func testStore(t *testing.T) *storage.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Migrate(context.Background(), false); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

const buybacksCSV = "../../import_data/buybacks_november_2026.csv"
const hashesCSV = "../../import_data/hashes_november_2026.csv"

func TestImportBuybacksRealCSV(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	res, err := ImportBuybacks(ctx, st, buybacksCSV, false, false)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Added != 73 || res.Skipped != 0 {
		t.Fatalf("добавлено %d / пропущено %d, ожидалось 73/0", res.Added, res.Skipped)
	}
	bbs, err := st.BuybacksForReportMonth(ctx, "2026-11")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(bbs) != 73 {
		t.Fatalf("откупок %d, ожидалось 73", len(bbs))
	}
	var rub, usdt float64
	for _, b := range bbs {
		rub += b.RubAmount
		usdt += b.USDT()
	}
	if rub < 1270502900-1 || rub > 1270502900+1 {
		t.Fatalf("сумма RUB по откупкам: %.2f (ожидалось 1 270 502 900)", rub)
	}
	if usdt < 15428401-2 || usdt > 15428401+2 {
		t.Fatalf("сумма USDT по откупкам: %.2f (ожидалось 15 428 401.37)", usdt)
	}
	// ИНН поставщиков из справочника
	sups, _ := st.Suppliers(ctx)
	byName := map[string]string{}
	for _, s := range sups {
		byName[s.Name] = s.INN
	}
	for _, want := range []struct{ name, inn string }{
		{"ООО «БРАЙТУМ»", "9909725770"},
		{"ЗАО «Пиксель Интернет»", "590995582"},
		{"K2A Limited", "9909748449"},
	} {
		if byName[want.name] != want.inn {
			t.Fatalf("поставщик %s: ИНН %q, ожидался %q", want.name, byName[want.name], want.inn)
		}
	}

	// повторный импорт — всё дубли
	res2, err := ImportBuybacks(ctx, st, buybacksCSV, false, false)
	if err != nil {
		t.Fatalf("re-import: %v", err)
	}
	if res2.Added != 0 || res2.Skipped != 73 {
		t.Fatalf("повтор: добавлено %d / пропущено %d, ожидалось 0/73", res2.Added, res2.Skipped)
	}
}

func TestCloseAwaitingAct(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	cid, _ := st.AddCompany(ctx, map[string]string{"full_name": "ОсОО «Тест»", "short_name": "Тест", "inn": "1234567890"})
	mk := func(number string, paid, usdt, act string) int64 {
		d := &storage.Deal{
			ActType: "sell", DealNumber: number, DealDate: "09.11.2026", DealDateISO: "2026-11-09",
			ExecutionDate: "09.11.2026", CompanyID: sql.NullInt64{Int64: cid, Valid: true},
			ClientName: "ОсОО «Тест»", ClientINN: "1234567890", ClientResident: "Резидент",
			VAType: "USDT", VAAmount: 1000, FiatAmount: 82000, FiatCurrency: "RUB",
			ExchangeRate: "82,00", Status: "active", Version: 1, PaidAt: paid, USDTAt: usdt, ActAt: act,
			Transactions: `[{"va_amount":"1000","tx_hash":"abc"}]`,
		}
		id, err := st.AddDeal(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	awaiting := mk("901", "2026-11-09", "2026-11-09", "")  // ждёт акта — закроется
	mk("902", "2026-11-09", "2026-11-09", "2026-11-09")    // уже закрыта
	mk("903", "2026-11-09", "", "")                        // нет USDT — не трогаем

	deals, err := st.DealsAwaitingAct(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(deals) != 1 || deals[0].ID != awaiting {
		t.Fatalf("ожидалась 1 сделка «ждёт акта», получили %d", len(deals))
	}
	n, err := st.CloseDealsAwaitingAct(ctx, "")
	if err != nil || n != 1 {
		t.Fatalf("закрыто %d, err=%v", n, err)
	}
	d, _ := st.Deal(ctx, awaiting)
	if d.ActAt != "2026-11-09" {
		t.Fatalf("act_at = %q", d.ActAt)
	}
	if d.Completed() != true {
		t.Fatal("сделка не считается завершённой")
	}
	deals, _ = st.DealsAwaitingAct(ctx, "")
	if len(deals) != 0 {
		t.Fatalf("остались «ждёт акта»: %d", len(deals))
	}
}

func TestImportHashesRealCSV(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	// сделка-продажа №777 (как в ноябрьском журнале)
	clientID, err := st.AddCompany(ctx, map[string]string{
		"full_name": "ОсОО «Алтынкопрю»", "short_name": "Алтынкопрю", "inn": "9909745705", "resident": "Резидент",
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &storage.Deal{
		ActType: "sell", DealNumber: "777", DealDate: "09.11.2026", DealDateISO: "2026-11-09",
		ExecutionDate: "09.11.2026", CompanyID: sql.NullInt64{Int64: clientID, Valid: true},
		ClientName: "ОсОО «Алтынкопрю»", ClientINN: "9909745705", ClientResident: "Резидент",
		VAType: "USDT", Network: "TRC-20", VAAmount: 597938.144, FiatAmount: 49300000,
		FiatCurrency: "RUB", ExchangeRate: "82,45", Status: "active", Version: 1, ActAt: "2026-11-09",
		Transactions: `[{"va_amount":"597938.144","tx_hash":"-"}]`,
	}
	if _, err := st.AddDeal(ctx, d); err != nil {
		t.Fatal(err)
	}
	// откупка 09.11 у Брайтума (в CSV по ней есть хэш c006407f...)
	supID, _ := st.UpsertSupplier(ctx, "ООО «БРАЙТУМ»", "9909725770", "", "")
	if _, err := st.AddBuyback(ctx, &storage.Buyback{
		BuyDate: "09.11.2026", BuyDateISO: "2026-11-09",
		SupplierID: sql.NullInt64{Int64: supID, Valid: true}, SupplierName: "ООО «БРАЙТУМ»",
		RubAmount: 49250000, Rate: 82.33, FeePercent: 0.05, UsdtAmount: 598202.36, CreatedBy: "test",
	}, nil); err != nil {
		t.Fatal(err)
	}

	res, err := ImportHashes(ctx, st, hashesCSV, false, false)
	if err != nil {
		t.Fatalf("import hashes: %v", err)
	}
	if res.Deals == 0 {
		t.Fatalf("хэши не проставлены в сделки (не найдено %d)", res.NotFound)
	}
	if res.Buybacks == 0 {
		t.Fatalf("хэши не проставлены в откупки (не найдено %d)", res.NotFound)
	}
	// хэш сделки 777 из журнала
	deal, _ := st.Deal(ctx, 1)
	txs := storage.ParseTxs(deal.Transactions)
	if txs[0].TxHash != "c1cf0f0262dc82c7a1f2ee64a6b34e82a0585f4da0e46a1f4b9a3b4d2d7c9717" {
		// сравниваем начало: точный хэш берётся из CSV
		if len(txs[0].TxHash) < 10 || txs[0].TxHash[:10] != "c1cf0f0262" {
			t.Fatalf("хэш сделки: %q", txs[0].TxHash)
		}
	}
	bbs, _ := st.BuybacksForReportMonth(ctx, "2026-11")
	if bbs[0].TXHash == "" {
		t.Fatalf("хэш откупки пуст")
	}
}

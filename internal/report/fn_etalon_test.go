package report

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"hodler-doc-bot/internal/storage"
)

// testStore — временная БД с миграциями.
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

func addSellDeal(t *testing.T, st *storage.Store, ctx context.Context, companyID int64,
	number, dateISO string, usdt, rub float64, rate string) int64 {
	t.Helper()
	d := &storage.Deal{
		ActType: "sell", DealNumber: number,
		DealDate: ru(dateISO), DealDateISO: dateISO, ExecutionDate: ru(dateISO),
		CompanyID: sql.NullInt64{Int64: companyID, Valid: true},
		ClientName: "ОсОО «Алтынкопрю»", ClientINN: "9909745705", ClientResident: "Резидент",
		VAType: "USDT", Network: "TRC-20", VAAmount: usdt, FiatAmount: rub,
		FiatCurrency: "RUB", ExchangeRate: rate, KVVO: "99082",
		ClientWallet: "TU6s2tArAAo5rLYTdrPM5ezwhv1NSt8m73", OperatorWallet: "TA1JsfZEe64XprMsHspDYGvqBu8ouYhqkq",
		Transactions: `[{"va_amount":"` + fmtNum(usdt) + `","tx_hash":"abc"}]`,
		Status:       "active", Version: 1, ActAt: dateISO, TaxPercent: 5, FeePercent: 0.05,
		ReferrerName: "Дмитрий Долинск", ReferralPercent: 20,
	}
	id, err := st.AddDeal(ctx, d)
	if err != nil {
		t.Fatalf("add deal: %v", err)
	}
	return id
}

func fmtNum(f float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", f), "0"), ".")
}

func ru(iso string) string {
	if len(iso) == 10 {
		return iso[8:10] + "." + iso[5:7] + "." + iso[0:4]
	}
	return iso
}

func TestBuildFNReportEtalon(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	// клиенты
	clientID, err := st.AddCompany(ctx, map[string]string{
		"full_name": "ОсОО «Алтынкопрю»", "short_name": "Алтынкопрю", "inn": "9909745705",
		"resident": "Резидент", "address": "г. Бишкек", "wallet": "TU6s2tArAAo5rLYTdrPM5ezwhv1NSt8m73",
	})
	if err != nil {
		t.Fatalf("add company: %v", err)
	}
	// поставщик с ИНН
	supID, err := st.UpsertSupplier(ctx, "ООО «БРАЙТУМ»", "9909725770", "TX2xWExhK74UhmPk76ECZ6k5vdXSs6LGRC", "Нерезидент")
	if err != nil {
		t.Fatalf("upsert supplier: %v", err)
	}
	// откупки
	b := &storage.Buyback{
		BuyDate: "09.11.2026", BuyDateISO: "2026-11-09",
		SupplierID: sql.NullInt64{Int64: supID, Valid: true}, SupplierName: "ООО «БРАЙТУМ»",
		RubAmount: 49250000, Rate: 82.33, FeePercent: 0.05, UsdtAmount: 598202.36,
		TXHash: "c006407f466f", CreatedBy: "test",
	}
	if _, err := st.AddBuyback(ctx, b, nil); err != nil {
		t.Fatalf("add buyback: %v", err)
	}
	// продажи
	addSellDeal(t, st, ctx, clientID, "777", "2026-11-09", 597938.14, 49300000, "82,45")
	addSellDeal(t, st, ctx, clientID, "779", "2026-11-10", 53236.54, 4400000, "82,65")

	settings, _ := st.Settings(ctx)
	build := func() string {
		deals, _ := st.DealsForMonth(ctx, "2026-11")
		buybacks, _ := st.BuybacksForReportMonth(ctx, "2026-11")
		companies, _ := st.Companies(ctx)
		path := filepath.Join(t.TempDir(), "fn.xlsx")
		opts := &FNOptions{Month: "2026-11", Deals: deals, Buybacks: buybacks,
			Companies: companies, Settings: settings, FlatRate: 1.05}
		if err := BuildFNReportEtalon(path, opts); err != nil {
			t.Fatalf("build: %v", err)
		}
		return path
	}
	path := build()

	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatalf("open xlsx: %v", err)
	}
	defer f.Close()
	wantSheets := []string{"Общие сведения", "Деятельность", "рез.нерез.", "Продажа", "Покупка",
		"RUB", "Обмен ВА-ВА", "Торги - Общие сведения", "Торги - Деятельность", "нерезид",
		"Торги - Сделки", "Расчёт прибыли"}
	got := f.GetSheetList()
	if len(got) != len(wantSheets) {
		t.Fatalf("листов %d, ожидалось %d: %v", len(got), len(wantSheets), got)
	}
	for i, want := range wantSheets {
		if got[i] != want {
			t.Fatalf("лист %d: %q, ожидался %q", i, got[i], want)
		}
	}

	// Продажа: поставщик с ИНН из справочника, N = USDT
	saleName, _ := f.GetCellValue("Продажа", "C4")
	if !strings.Contains(saleName, "БРАЙТУМ") || !strings.Contains(saleName, "9909725770") {
		t.Fatalf("Продажа C4 = %q — нет названия/ИНН поставщика", saleName)
	}
	if n, _ := f.GetCellValue("Продажа", "M4"); n != "598202.36" && n != "598202.4" {
		t.Fatalf("Продажа M4 = %q — объём USDT справочно", n)
	}
	// Покупка: клиент из справочника компаний с ИНН
	buyName, _ := f.GetCellValue("Покупка", "C4")
	if !strings.Contains(buyName, "Алтынкопрю") || !strings.Contains(buyName, "9909745705") {
		t.Fatalf("Покупка C4 = %q", buyName)
	}
	// Итого на листе Покупка
	tot, _ := f.GetCellValue("Покупка", "A6")
	if tot != "Итого" {
		t.Fatalf("Покупка A6 = %q (ожидалось Итого)", tot)
	}
	// RUB: 30 дней ноября
	rubLast, _ := f.GetCellValue("RUB", "A31")
	if rubLast == "" {
		t.Fatalf("RUB A31 пусто — дней месяца нет")
	}
	// Расчёт прибыли: чистая прибыль формулой
	if formula, _ := f.GetCellFormula("Расчёт прибыли", "C16"); formula == "" {
		t.Fatalf("Расчёт прибыли C16 — нет формулы")
	}
	// Деятельность: объём по формулам
	if formula, _ := f.GetCellFormula("Деятельность", "C16"); formula == "" {
		t.Fatalf("Деятельность C16 — нет формулы")
	}

	// Ключевое требование: смена названия/ИНН поставщика → отчёт обновился
	if err := st.UpdateSupplierField(ctx, supID, "name", "ООО «БРАЙТУМ» (TRADEX)"); err != nil {
		t.Fatalf("rename supplier: %v", err)
	}
	if err := st.UpdateSupplierField(ctx, supID, "inn", "9909725771"); err != nil {
		t.Fatalf("set inn: %v", err)
	}
	path2 := build()
	f2, err := excelize.OpenFile(path2)
	if err != nil {
		t.Fatalf("open xlsx2: %v", err)
	}
	defer f2.Close()
	name2, _ := f2.GetCellValue("Продажа", "C4")
	if !strings.Contains(name2, "TRADEX") || !strings.Contains(name2, "9909725771") {
		t.Fatalf("после правки поставщика Продажа C4 = %q — отчёт не обновился", name2)
	}
}

func TestReportUsesNBKRRates(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	companies, _ := st.Companies(ctx)
	settings, _ := st.Settings(ctx)
	// курсы «из базы» приоритетнее встроенных 2026
	rates := map[string]float64{}
	usd := map[string]float64{"2026-11-30": 99.99}
	for _, d := range monthDaysOf("2026-11") {
		rates[d] = 1.1111
	}
	path := filepath.Join(t.TempDir(), "fn.xlsx")
	if err := BuildFNReportEtalon(path, &FNOptions{
		Month: "2026-11", Companies: companies, Settings: settings,
		Rates: rates, USDRates: usd,
	}); err != nil {
		t.Fatalf("build: %v", err)
	}
	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if v, _ := f.GetCellValue("RUB", "B2"); v != "1.1111" {
		t.Fatalf("RUB B2 = %q, ожидалось 1.1111 (курс из базы)", v)
	}
	if v, _ := f.GetCellValue("RUB", "B31"); v != "1.1111" {
		t.Fatalf("RUB B31 = %q, ожидалось 1.1111", v)
	}
	if v, _ := f.GetCellValue("RUB", "E2"); v != "99.99" {
		t.Fatalf("RUB E2 (USD) = %q, ожидалось 99.99", v)
	}
}

func TestReportWithExchangeExtras(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	companies, _ := st.Companies(ctx)
	settings, _ := st.Settings(ctx)
	rates := map[string]float64{}
	for _, d := range monthDaysOf("2026-11") {
		rates[d] = 1.0657
	}
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "fn.xlsx")
	err := BuildFNReportEtalon(path, &FNOptions{
		Month: "2026-11", Companies: companies, Settings: settings, Rates: rates,
		ExtraBuy: []ExtraRow{
			{Date: day, Name: "Exchange Management LLC ИНН 400429461", Resident: "Нерезидент",
				VAType: "USDT", Rate: 84.759249, Rub: 500000, USDT: 5899.061164},
			{Date: day, Name: "Ашихмин Данила Дмитриевич ID HD5KWXRBNWR3", Resident: "Нерезидент",
				VAType: "USDT", Rate: 85.113849, Rub: 468.31, USDT: 5.502107},
		},
		ExtraSale: []ExtraRow{
			{Date: day2, Name: "Волков Павел Владимирович ID HDXQHW4HJA37", Resident: "Нерезидент",
				VAType: "USDT", Rate: 80.2965, Rub: 566090.33, USDT: 7050},
		},
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Покупка: 2 строки биржи + Итого
	if v, _ := f.GetCellValue("Покупка", "C4"); !strings.Contains(v, "Exchange Management LLC") {
		t.Fatalf("Покупка C4 = %q", v)
	}
	if v, _ := f.GetCellValue("Покупка", "A6"); v != "Итого" {
		t.Fatalf("Покупка A6 = %q (ожидалось Итого)", v)
	}
	// Продажа: 1 строка + Итого
	if v, _ := f.GetCellValue("Продажа", "C4"); !strings.Contains(v, "Волков") {
		t.Fatalf("Продажа C4 = %q", v)
	}
	if v, _ := f.GetCellValue("Продажа", "A5"); v != "Итого" {
		t.Fatalf("Продажа A5 = %q", v)
	}
	if v, _ := f.GetCellValue("Продажа", "M4"); v != "7050" && v != "7,050.00" {
		t.Fatalf("Продажа M4 = %q", v)
	}
}

func monthDaysOf(month string) []string {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return nil
	}
	var out []string
	for d := t; d.Month() == t.Month(); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out
}

func TestBuybackDedupeAndHash(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	supID, err := st.UpsertSupplier(ctx, "K2A Limited", "9909748449", "TMfE2Vz4y3G8dfnQhcUNuTGijQYiiTDfsT", "")
	if err != nil {
		t.Fatal(err)
	}
	b := &storage.Buyback{BuyDate: "24.11.2026", BuyDateISO: "2026-11-24",
		SupplierID: sql.NullInt64{Int64: supID, Valid: true}, SupplierName: "K2A Limited",
		RubAmount: 47130000, Rate: 82.19, FeePercent: 0.05, UsdtAmount: 573427.42, CreatedBy: "test"}
	if _, err := st.AddBuyback(ctx, b, nil); err != nil {
		t.Fatal(err)
	}
	// дубль не находится
	if id, _ := st.FindBuyback(ctx, "2026-11-24", "K2A Limited", 47130000); id == 0 {
		t.Fatal("FindBuyback не нашёл откупку")
	}
	// хэш
	list, _ := st.BuybacksForReportMonth(ctx, "2026-11")
	if len(list) != 1 {
		t.Fatalf("откупок %d", len(list))
	}
	if err := st.SetBuybackHash(ctx, list[0].ID, "d3708c355df65086"); err != nil {
		t.Fatal(err)
	}
	list, _ = st.BuybacksForReportMonth(ctx, "2026-11")
	if list[0].TXHash != "d3708c355df65086" {
		t.Fatalf("хэш откупки: %q", list[0].TXHash)
	}
	// USDT из usdt_amount, а не из рубли/курс
	if u := list[0].USDT(); u < 573427 || u > 573428 {
		t.Fatalf("USDT = %v", u)
	}
}

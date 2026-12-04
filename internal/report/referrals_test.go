package report

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"

	"hodler-doc-bot/internal/storage"
)

func TestBuildReferralReport(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	refID, err := st.AddReferrer(ctx, "Дмитрий Долинск", 20)
	if err != nil {
		t.Fatal(err)
	}
	compID, err := st.AddCompany(ctx, map[string]string{
		"full_name": "ОсОО «Алтынкопрю»", "short_name": "Алтынкопрю", "inn": "9909745705", "resident": "Резидент",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCompanyReferrer(ctx, compID, refID); err != nil {
		t.Fatal(err)
	}
	// две сделки с рефералом
	mk := func(number, iso string, usdt, rub float64, rate string) {
		d := &storage.Deal{
			ActType: "sell", DealNumber: number, DealDate: ru(iso), DealDateISO: iso,
			ExecutionDate: ru(iso), CompanyID: sql.NullInt64{Int64: compID, Valid: true},
			ClientName: "ОсОО «Алтынкопрю»", ClientINN: "9909745705", ClientResident: "Резидент",
			VAType: "USDT", VAAmount: usdt, FiatAmount: rub, FiatCurrency: "RUB",
			ExchangeRate: rate, Status: "active", Version: 1, ActAt: iso,
			Transactions: `[{"va_amount":"` + fmtNum(usdt) + `","tx_hash":"abc"}]`,
			TaxPercent: 5, FeePercent: 0.05, ReferrerName: "Дмитрий Долинск", ReferralPercent: 20,
		}
		if _, err := st.AddDeal(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	mk("777", "2026-11-09", 597938.14, 49300000, "82,45")
	mk("779", "2026-11-10", 53236.54, 4400000, "82,65")

	refs, _ := st.Referrers(ctx)
	companies, _ := st.Companies(ctx)
	deals, _ := st.RecentDeals(ctx, 1000, 0)
	if len(deals) != 2 {
		t.Fatalf("сделок: %d", len(deals))
	}
	// у сделок должен быть BuyRate только если привязана откупка — без откупки ЧКД=0;
	// привяжем откупку, чтобы реферал посчитался
	supID, _ := st.UpsertSupplier(ctx, "ООО «БРАЙТУМ»", "9909725770", "", "")
	bb := &storage.Buyback{BuyDate: "09.11.2026", BuyDateISO: "2026-11-09",
		SupplierID: sql.NullInt64{Int64: supID, Valid: true}, SupplierName: "ООО «БРАЙТУМ»",
		RubAmount: 49250000, Rate: 82.33, FeePercent: 0.05, CreatedBy: "test"}
	if _, err := st.AddBuyback(ctx, bb, nil); err != nil {
		t.Fatal(err)
	}
	// привяжем сделки к откупке (для BuyRate)
	if _, err := st.DB().ExecContext(ctx, "UPDATE deals SET buyback_id=1"); err != nil {
		t.Fatal(err)
	}
	deals, _ = st.RecentDeals(ctx, 1000, 0)

	path := filepath.Join(t.TempDir(), "refs.xlsx")
	payouts := []*storage.TreasuryOp{
		{ID: 1, OpDate: "2026-11-20", Kind: "referral", USDT: 100, ReferrerName: "Дмитрий Долинск",
			Note: "выплата за ноябрь", PeriodFrom: "2026-11-01", PeriodTo: "2026-11-30", CreatedBy: "egor"},
		{ID: 2, OpDate: "2026-11-28", Kind: "referral", USDT: 50, ReferrerName: "Дмитрий Долинск",
			Note: "доплата", CreatedBy: "egor"},
	}
	if err := BuildReferralReport(path, refs, companies, deals, payouts, "Ноябрь 2026"); err != nil {
		t.Fatalf("build: %v", err)
	}
	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want := []string{"Сводка", "По компаниям", "По сделкам", "Выплаты"}
	got := f.GetSheetList()
	if len(got) != 4 {
		t.Fatalf("листов: %v", got)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("лист %d: %q", i, got[i])
		}
	}
	// выплаты: от последней даты к старшей
	if v, _ := f.GetCellValue("Выплаты", "A2"); v != "28.11.2026" {
		t.Fatalf("Выплаты A2 = %q (ожидалась последняя дата)", v)
	}
	if v, _ := f.GetCellValue("Выплаты", "C2"); v != "50" && v != "50.00" {
		t.Fatalf("Выплаты C2 = %q", v)
	}
	if v, _ := f.GetCellValue("Сводка", "A2"); v != "Дмитрий Долинск" {
		t.Fatalf("Сводка A2 = %q", v)
	}
	if v, _ := f.GetCellValue("Сводка", "B2"); v != "20" {
		t.Fatalf("процент = %q", v)
	}
	if v, _ := f.GetCellValue("По компаниям", "B2"); v != "ОсОО «Алтынкопрю»" {
		t.Fatalf("По компаниям B2 = %q", v)
	}
	if v, _ := f.GetCellValue("По сделкам", "B2"); v == "" {
		t.Fatal("По сделкам B2 пусто")
	}
	// реферал посчитан (ЧКД > 0 при курсе откупки 82.33 и курсе клиента 82.45)
	if v, _ := f.GetCellValue("Сводка", "I2"); v == "0" || v == "" {
		t.Fatalf("реферальные = %q (ожидалось > 0)", v)
	}
}

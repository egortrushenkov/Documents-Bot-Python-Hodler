package nbkr

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"hodler-doc-bot/internal/storage"
)

// Выдержка из ответа НБКР (valuta_id=44 — рублей за 1 сом).
const sampleHTML = `<table><tr><td>Дата</td><td>Курс</td></tr>
<tr><td>30.11.2026</td><td>1,0657&nbsp;&nbsp;</td></tr>
<tr><td>29.11.2026</td><td>1,0657&nbsp;&nbsp;</td></tr>
<tr><td>27.11.2026</td><td>1,0575&nbsp;&nbsp;</td></tr>
<tr><td>02.11.2026</td><td>1,0782&nbsp;&nbsp;</td></tr></table>`

func TestParseRates(t *testing.T) {
	rates, err := parseRates(sampleHTML)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rates) != 4 {
		t.Fatalf("курсов %d, ожидалось 4: %v", len(rates), rates)
	}
	if rates["2026-11-30"] != 1.0657 || rates["2026-11-02"] != 1.0782 {
		t.Fatalf("значения: %v", rates)
	}
	if _, err := parseRates("<html><body>нет таблицы</body></html>"); err == nil {
		t.Fatal("ожидалась ошибка при пустом ответе")
	}
}

func testStore(t *testing.T) *storage.Store {
	t.Helper()
	st, err := storage.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Migrate(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	return st
}

// Месяц полностью есть в базе — сеть не нужна.
func TestEnsureMonthRatesFromDB(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	days := MonthDays("2026-11")
	if len(days) != 30 {
		t.Fatalf("дней в ноябре: %d", len(days))
	}
	rows := make([]storage.RateRow, 0, len(days))
	for i, d := range days {
		rows = append(rows, storage.RateRow{Date: d, Rub: 1.05 + float64(i)/1000, Usd: 87.45})
	}
	if err := st.SaveRates(ctx, rows); err != nil {
		t.Fatal(err)
	}
	res, err := EnsureMonthRates(ctx, st, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if res.Source != "база" {
		t.Fatalf("источник %q, ожидалось «база»", res.Source)
	}
	if len(res.Rub) != 30 || len(res.Usd) != 30 {
		t.Fatalf("курсы: RUB %d, USD %d", len(res.Rub), len(res.Usd))
	}
	if res.Rub["2026-11-01"] != 1.05 {
		t.Fatalf("RUB 01.11 = %v", res.Rub["2026-11-01"])
	}
	// повторный вызов не дублирует
	res2, _ := EnsureMonthRates(ctx, st, "2026-11")
	if res2.FetchedRub != 0 || res2.FetchedUsd != 0 {
		t.Fatalf("должно быть без догрузки: %+v", res2)
	}
}

// Живой запрос к НБКР — только при NBKR_LIVE=1 (иначе пропуск).
func TestFetchLive(t *testing.T) {
	if os.Getenv("NBKR_LIVE") == "" {
		t.Skip("живой запрос к НБКР не запускается без NBKR_LIVE=1")
	}
	ctx := context.Background()
	rub, err := FetchRates(ctx, "2026-11-01", "2026-11-30", 44)
	if err != nil {
		t.Fatalf("RUB: %v", err)
	}
	if len(rub) < 28 {
		t.Fatalf("RUB дней: %d", len(rub))
	}
	usd, err := FetchRates(ctx, "2026-11-01", "2026-11-30", 15)
	if err != nil {
		t.Fatalf("USD: %v", err)
	}
	if len(usd) < 28 {
		t.Fatalf("USD дней: %d", len(usd))
	}
	t.Logf("RUB 30.11=%v, USD 30.11=%v", rub["2026-11-30"], usd["2026-11-30"])
}

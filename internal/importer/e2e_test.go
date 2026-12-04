package importer

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"hodler-doc-bot/internal/report"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

// TestReportTotalsAfterImport — импорт откупок → эталонный отчёт:
// лист «Продажа» = 73 строки, Итого G = 1 270 502 900 (как в согласованном файле).
func TestReportTotalsAfterImport(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	if _, err := ImportBuybacks(ctx, st, buybacksCSV, false, false); err != nil {
		t.Fatalf("import: %v", err)
	}
	buybacks, err := st.BuybacksForReportMonth(ctx, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	companies, _ := st.Companies(ctx)
	settings, _ := st.Settings(ctx)
	path := filepath.Join(t.TempDir(), "fn.xlsx")
	if err := report.BuildFNReportEtalon(path, &report.FNOptions{
		Month: "2026-11", Deals: nil, Buybacks: buybacks, Companies: companies,
		Settings: settings, FlatRate: 1.05,
	}); err != nil {
		t.Fatalf("build: %v", err)
	}
	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// строки 4.. — 73 откупки до «Итого»; G в колонке 7 (число в денежном формате)
	sumRub := 0.0
	rows := 0
	for r := 4; r <= 200; r++ {
		a, _ := f.GetCellValue("Продажа", cell(1, r))
		if a == "Итого" || a == "" {
			break
		}
		v, _ := f.GetCellValue("Продажа", cell(7, r))
		sumRub += util.ToFloat(strings.NewReplacer(",", "", " ", "").Replace(v))
		rows++
	}
	if rows != 73 {
		t.Fatalf("строк в Продаже: %d, ожидалось 73", rows)
	}
	if sumRub < 1270502900-1 || sumRub > 1270502900+1 {
		t.Fatalf("Итого Продажа G = %.2f, ожидалось 1 270 502 900", sumRub)
	}
	// «Итого» сразу после данных
	tot, _ := f.GetCellValue("Продажа", cell(1, rows+4))
	if tot != "Итого" {
		t.Fatalf("Продажа A%d = %q, ожидалось Итого", rows+4, tot)
	}
	// поставщики с ИНН в строках (Брайтум, Пиксель, K2A — у AFG/WhiteBird ИНН нет)
	for _, r := range []int{4, 17, 40} {
		name, _ := f.GetCellValue("Продажа", cell(3, r))
		if name == "" || !strings.Contains(name, "ИНН") {
			t.Fatalf("Продажа строка %d: %q — нет ИНН поставщика", r, name)
		}
	}
	// лист Покупка пуст, кроме Итого
	if v, _ := f.GetCellValue("Покупка", cell(1, 4)); v != "Итого" {
		t.Fatalf("Покупка A4 = %q, ожидалось Итого (сделок не грузили)", v)
	}
}

func cell(col, row int) string {
	name, _ := excelize.CoordinatesToCellName(col, row)
	return name
}

// сохранить ссылку на storage, чтобы импорт не считался неиспользуемым
var _ = storage.OwnerSupplier

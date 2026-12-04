package importer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"

	"hodler-doc-bot/internal/report"
)

func TestDebugCells(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	if _, err := ImportBuybacks(ctx, st, buybacksCSV, false); err != nil {
		t.Fatal(err)
	}
	buybacks, _ := st.BuybacksForReportMonth(ctx, "2026-11")
	companies, _ := st.Companies(ctx)
	settings, _ := st.Settings(ctx)
	path := filepath.Join(t.TempDir(), "fn.xlsx")
	if err := report.BuildFNReportEtalon(path, &report.FNOptions{
		Month: "2026-11", Buybacks: buybacks, Companies: companies,
		Settings: settings, FlatRate: 1.05,
	}); err != nil {
		t.Fatal(err)
	}
	f, _ := excelize.OpenFile(path)
	defer f.Close()
	for _, c := range []string{"A4", "B4", "C4", "D4", "E4", "F4", "G4", "H4", "M4", "A77", "G77", "A5", "G5"} {
		v, _ := f.GetCellValue("Продажа", c)
		fm, _ := f.GetCellFormula("Продажа", c)
		t.Logf("%s = %q (formula=%q)", c, v, fm)
	}
}

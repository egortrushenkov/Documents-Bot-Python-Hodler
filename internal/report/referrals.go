package report

import (
	"fmt"
	"sort"
	"time"

	"github.com/xuri/excelize/v2"

	"hodler-doc-bot/internal/profit"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

// RefCompanyRow — строка сводки по компании реферала.
type RefCompanyRow struct {
	Referrer  string
	Company   string
	INN       string
	Resident  string
	Deals     int
	Rub       float64
	USDT      float64
	CKD       float64
	Tax       float64
	Referral  float64
	ReferralR float64 // реферальные в ₽ (USDT × курс откупки по сделке)
}

// RefDealRow — строка по сделке.
type RefDealRow struct {
	Date      string
	Number    string
	Referrer  string
	Company   string
	Client    string
	Rub       float64
	ClientRate float64
	BuyRate   float64
	USDT      float64
	CKD       float64
	Tax       float64
	Referral  float64
	Net       float64
}

// ReferralSummary — агрегат по рефералу.
type ReferralSummary struct {
	Name      string
	Percent   float64
	Companies int
	Deals     int
	Rub       float64
	USDT      float64
	CKD       float64
	Tax       float64
	Referral  float64
	ReferralR float64
}

type refBuilder struct {
	byRef  map[string]*ReferralSummary
	byComp map[string]*RefCompanyRow // ключ: реферал|компания
	deals  []RefDealRow
}

// CollectReferrals — считает сводку и строки по сделкам (ЧКД/налог/реферал — profit.Compute).
func CollectReferrals(companies []*storage.Company, deals []*storage.Deal) (*refBuilder, []ReferralSummary) {
	b := &refBuilder{byRef: map[string]*ReferralSummary{}, byComp: map[string]*RefCompanyRow{}}
	compByID := map[int64]*storage.Company{}
	for _, c := range companies {
		compByID[c.ID] = c
	}
	for _, d := range deals {
		if d.ActType != "sell" || d.Cancelled() {
			continue
		}
		r := profit.Compute(d)
		ref := d.ReferrerName
		if ref == "" {
			ref = "—"
		}
		var comp *storage.Company
		if d.CompanyID.Valid {
			comp = compByID[d.CompanyID.Int64]
		}
		compName, inn, resident := d.ClientName, d.ClientINN, d.ClientResident
		if comp != nil {
			compName, inn = comp.FullName, comp.INN
			if comp.Resident != "" {
				resident = comp.Resident
			}
		}
		key := ref + "|" + compName
		cr := b.byComp[key]
		if cr == nil {
			cr = &RefCompanyRow{Referrer: ref, Company: compName, INN: inn, Resident: resident}
			b.byComp[key] = cr
		}
		cr.Deals++
		cr.Rub += r.Rub
		cr.USDT += r.Volume
		cr.CKD += r.CKD
		cr.Tax += r.Tax
		cr.Referral += r.Referral
		if r.BuyRate > 0 {
			cr.ReferralR += r.Referral * r.BuyRate
		}

		s := b.byRef[ref]
		if s == nil {
			s = &ReferralSummary{Name: ref}
			b.byRef[ref] = s
		}
		s.Deals++
		s.Rub += r.Rub
		s.USDT += r.Volume
		s.CKD += r.CKD
		s.Tax += r.Tax
		s.Referral += r.Referral
		if r.BuyRate > 0 {
			s.ReferralR += r.Referral * r.BuyRate
		}

		b.deals = append(b.deals, RefDealRow{
			Date: d.DealDate, Number: d.DealNumber, Referrer: ref, Company: compName,
			Client: d.ClientName, Rub: r.Rub, ClientRate: r.ClientRate, BuyRate: r.BuyRate,
			USDT: r.Volume, CKD: r.CKD, Tax: r.Tax, Referral: r.Referral, Net: r.Net,
		})
	}
	// проценты и число компаний
	for _, s := range b.byRef {
		s.Companies = 0
		for _, cr := range b.byComp {
			if cr.Referrer == s.Name {
				s.Companies++
			}
		}
	}
	var out []ReferralSummary
	for _, s := range b.byRef {
		out = append(out, *s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Referral > out[j].Referral })
	sort.SliceStable(b.deals, func(i, j int) bool { return b.deals[i].Date < b.deals[j].Date })
	return b, out
}

// FillRefPercent — подставляет проценты рефералов из справочника.
func FillRefPercent(sum []ReferralSummary, refs []storage.Referrer) {
	for i := range sum {
		for _, r := range refs {
			if r.Name == sum[i].Name {
				sum[i].Percent = r.Percent
			}
		}
	}
}

// BuildReferralReport — XLSX: сводка по рефералам, по компаниям, по сделкам.
func BuildReferralReport(path string, refs []storage.Referrer, companies []*storage.Company, deals []*storage.Deal) error {
	b, summary := CollectReferrals(companies, deals)
	FillRefPercent(summary, refs)

	f := excelize.NewFile()
	defer f.Close()
	st, err := makeStyles(f)
	if err != nil {
		return err
	}

	header := func(sheet string, cols []string) {
		for i, name := range cols {
			put(f, sheet, i+1, 1, name)
		}
		styleRange(f, sheet, 1, 1, len(cols), 1, st.header)
		_ = f.SetPanes(sheet, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})
	}

	// ── Сводка ──
	if err := f.SetSheetName("Sheet1", "Сводка"); err != nil {
		return err
	}
	header("Сводка", []string{"Реферал", "Процент, %", "Клиентов", "Сделок", "Объём, ₽",
		"Объём, USDT", "ЧКД, USDT", "Налог 5%, USDT", "Реферальные, USDT", "Реферальные, ₽"})
	r := 2
	var tot ReferralSummary
	for _, s := range summary {
		put(f, "Сводка", 1, r, s.Name)
		put(f, "Сводка", 2, r, s.Percent)
		put(f, "Сводка", 3, r, s.Companies)
		put(f, "Сводка", 4, r, s.Deals)
		put(f, "Сводка", 5, r, util.Round2(s.Rub))
		put(f, "Сводка", 6, r, util.Round2(s.USDT))
		put(f, "Сводка", 7, r, util.Round2(s.CKD))
		put(f, "Сводка", 8, r, util.Round2(s.Tax))
		put(f, "Сводка", 9, r, util.Round2(s.Referral))
		put(f, "Сводка", 10, r, util.Round2(s.ReferralR))
		styleRange(f, "Сводка", 1, r, 10, r, st.cell)
		styleRange(f, "Сводка", 5, r, 10, r, st.money)
		tot.Rub += s.Rub
		tot.USDT += s.USDT
		tot.CKD += s.CKD
		tot.Tax += s.Tax
		tot.Referral += s.Referral
		tot.ReferralR += s.ReferralR
		tot.Deals += s.Deals
		r++
	}
	put(f, "Сводка", 1, r, "Итого")
	put(f, "Сводка", 4, r, tot.Deals)
	put(f, "Сводка", 5, r, fmt.Sprintf("=SUM(E2:E%d)", r-1))
	put(f, "Сводка", 6, r, fmt.Sprintf("=SUM(F2:F%d)", r-1))
	put(f, "Сводка", 7, r, fmt.Sprintf("=SUM(G2:G%d)", r-1))
	put(f, "Сводка", 8, r, fmt.Sprintf("=SUM(H2:H%d)", r-1))
	put(f, "Сводка", 9, r, fmt.Sprintf("=SUM(I2:I%d)", r-1))
	put(f, "Сводка", 10, r, fmt.Sprintf("=SUM(J2:J%d)", r-1))
	styleRange(f, "Сводка", 1, r, 10, r, st.cell)
	styleRange(f, "Сводка", 1, r, 1, r, st.totalLabel)
	styleRange(f, "Сводка", 5, r, 10, r, st.totalMoney)

	// ── По компаниям ──
	if _, err := f.NewSheet("По компаниям"); err != nil {
		return err
	}
	header("По компаниям", []string{"Реферал", "Компания", "ИНН", "Резидент", "Сделок",
		"Объём, ₽", "Объём, USDT", "ЧКД, USDT", "Налог, USDT", "Реферальные, USDT", "Реферальные, ₽"})
	var comps []*RefCompanyRow
	for _, cr := range b.byComp {
		comps = append(comps, cr)
	}
	sort.SliceStable(comps, func(i, j int) bool {
		if comps[i].Referrer != comps[j].Referrer {
			return comps[i].Referrer < comps[j].Referrer
		}
		return comps[i].Rub > comps[j].Rub
	})
	r = 2
	for _, cr := range comps {
		put(f, "По компаниям", 1, r, cr.Referrer)
		put(f, "По компаниям", 2, r, cr.Company)
		put(f, "По компаниям", 3, r, cr.INN)
		put(f, "По компаниям", 4, r, cr.Resident)
		put(f, "По компаниям", 5, r, cr.Deals)
		put(f, "По компаниям", 6, r, util.Round2(cr.Rub))
		put(f, "По компаниям", 7, r, util.Round2(cr.USDT))
		put(f, "По компаниям", 8, r, util.Round2(cr.CKD))
		put(f, "По компаниям", 9, r, util.Round2(cr.Tax))
		put(f, "По компаниям", 10, r, util.Round2(cr.Referral))
		put(f, "По компаниям", 11, r, util.Round2(cr.ReferralR))
		styleRange(f, "По компаниям", 1, r, 11, r, st.cell)
		styleRange(f, "По компаниям", 6, r, 11, r, st.money)
		r++
	}

	// ── По сделкам ──
	if _, err := f.NewSheet("По сделкам"); err != nil {
		return err
	}
	header("По сделкам", []string{"Дата", "№", "Реферал", "Компания", "Клиент", "Объём, ₽",
		"Курс клиента", "Курс откупки", "Объём, USDT", "ЧКД, USDT", "Налог, USDT", "Реферал, USDT", "Чистая, USDT"})
	r = 2
	for _, d := range b.deals {
		put(f, "По сделкам", 1, r, d.Date)
		put(f, "По сделкам", 2, r, d.Number)
		put(f, "По сделкам", 3, r, d.Referrer)
		put(f, "По сделкам", 4, r, d.Company)
		put(f, "По сделкам", 5, r, d.Client)
		put(f, "По сделкам", 6, r, util.Round2(d.Rub))
		put(f, "По сделкам", 7, r, util.Round2(d.ClientRate))
		put(f, "По сделкам", 8, r, util.Round2(d.BuyRate))
		put(f, "По сделкам", 9, r, util.Round2(d.USDT))
		put(f, "По сделкам", 10, r, util.Round2(d.CKD))
		put(f, "По сделкам", 11, r, util.Round2(d.Tax))
		put(f, "По сделкам", 12, r, util.Round2(d.Referral))
		put(f, "По сделкам", 13, r, util.Round2(d.Net))
		styleRange(f, "По сделкам", 1, r, 13, r, st.cell)
		styleRange(f, "По сделкам", 6, r, 13, r, st.money)
		r++
	}

	widths := map[string][]float64{
		"Сводка":        {30, 12, 10, 10, 16, 14, 14, 14, 16, 16},
		"По компаниям":  {24, 36, 16, 12, 9, 16, 14, 14, 14, 16, 16},
		"По сделкам":    {12, 8, 22, 32, 30, 15, 12, 12, 14, 14, 14, 14, 14},
	}
	for sheet, ws := range widths {
		for i, w := range ws {
			col, _ := excelize.ColumnNumberToName(i + 1)
			_ = f.SetColWidth(sheet, col, col, w)
		}
	}
	_ = f.SetCellValue("Сводка", "A"+fmt.Sprint(r+2),
		"Сформировано "+time.Now().Format("02.01.2006 15:04")+": ЧКД/налог/реферал — по журналу сделок (profit.Compute)")
	_ = f.SetCellStyle("Сводка", "A"+fmt.Sprint(r+2), "A"+fmt.Sprint(r+2), st.bold)
	f.SetActiveSheet(0)
	return f.SaveAs(path)
}

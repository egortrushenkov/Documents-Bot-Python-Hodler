// Эталонный отчёт ФН: 12 листов как в образце Финнадзора
// (Общие сведения, Деятельность, рез.нерез., Продажа, Покупка, RUB,
// Обмен ВА-ВА, Торги - Общие сведения, Торги - Деятельность, нерезид,
// Торги - Сделки, Расчёт прибыли).
//
// Продажа — откупки (клиенты/поставщики продают нам), Покупка — продажи
// клиентам (клиенты покупают у нас). Названия и ИНН берутся из единых
// справочников: поставщики — из suppliers, клиенты — из companies.
package report

import (
	"fmt"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"

	"hodler-doc-bot/internal/profit"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

// FNOptions — данные для эталонного отчёта ФН.
type FNOptions struct {
	Month     string // 'YYYY-MM'
	Deals     []*storage.Deal
	Buybacks  []*storage.BuybackReportRow
	Companies []*storage.Company
	Settings  map[string]string
	FlatRate  float64 // запасной курс RUB→KGS (если даты нет в таблицах)

	// Курсы НБКР по датам (приоритетнее встроенной таблицы 2026).
	Rates    map[string]float64 // RUB за 1 сом
	USDRates map[string]float64 // сомов за 1 USD

	// Дополнительные строки из админки биржи: физлица/юрлица.
	ExtraBuy  []ExtraRow // в лист «Покупка» (клиент купил у нас, RUB→ВА)
	ExtraSale []ExtraRow // в лист «Продажа» (клиент продал нам, ВА→RUB)
}

// ExtraRow — строка из биржи для отчёта ФН.
type ExtraRow struct {
	Date     time.Time
	Name     string
	Resident string
	VAType   string
	Rate     float64
	Rub      float64
	USDT     float64
	Wallet   string
}

func (o *FNOptions) companyByID(id int64) *storage.Company {
	for _, c := range o.Companies {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func (o *FNOptions) monthDays() []string {
	t, err := time.Parse("2006-01", o.Month)
	if err != nil {
		return nil
	}
	var out []string
	for d := t; d.Month() == t.Month(); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out
}

func (o *FNOptions) lastDayISO() string {
	days := o.monthDays()
	if len(days) == 0 {
		return ""
	}
	return days[len(days)-1]
}

// rubRate — курс RUB/KGS на дату: база НБКР → встроенная таблица 2026 → плоский курс.
func (o *FNOptions) rubRate(iso string) (float64, bool) {
	if r, ok := o.Rates[iso]; ok && r > 0 {
		return r, true
	}
	if r, ok := rates2026RUB[iso]; ok && r > 0 {
		return r, true
	}
	if o.FlatRate > 0 {
		return o.FlatRate, false
	}
	return 0, false
}

func (o *FNOptions) usdRate(iso string) float64 {
	if r, ok := o.USDRates[iso]; ok && r > 0 {
		return r
	}
	if r, ok := rates2026USD[iso]; ok {
		return r
	}
	return 0
}

func (o *FNOptions) sellDeals() []*storage.Deal {
	var out []*storage.Deal
	for _, d := range o.Deals {
		if d.ActType == "sell" && !d.Cancelled() {
			out = append(out, d)
		}
	}
	return out
}

func (o *FNOptions) buyDeals() []*storage.Deal {
	var out []*storage.Deal
	for _, d := range o.Deals {
		if d.ActType == "buy" && !d.Cancelled() {
			out = append(out, d)
		}
	}
	return out
}

// counterparty — название и ИНН из единого справочника (компания клиента).
func (o *FNOptions) counterparty(d *storage.Deal) (name, inn, resident string) {
	name, inn, resident = d.ClientName, d.ClientINN, d.ClientResident
	if d.CompanyID.Valid {
		if c := o.companyByID(d.CompanyID.Int64); c != nil {
			name = c.FullName
			inn = c.INN
			if c.Resident != "" {
				resident = c.Resident
			}
		}
	}
	if resident == "" {
		resident = "Резидент"
	}
	name = strings.TrimSpace(name)
	if inn != "" {
		return name + " ИНН " + inn, inn, resident
	}
	return name, inn, resident
}

// supplierRow — поставщик из справочника (название + ИНН), fallback — снимок в откупке.
func (o *FNOptions) supplierRow(r *storage.BuybackReportRow) (name, inn, resident string) {
	name, inn, resident = r.SupplierName, r.SupplierINN, r.SupplierResident
	if resident == "" {
		resident = "Нерезидент"
	}
	name = strings.TrimSpace(name)
	if inn != "" {
		return name + " ИНН " + inn, inn, resident
	}
	return name, inn, resident
}

// dated — значение даты как time.Time для формата ДД.ММ.ГГГГ.
func dated(iso string) any {
	if t, err := time.Parse("2006-01-02", iso); err == nil {
		return t
	}
	return iso
}

func formulaIf(ok bool, f string) any {
	if ok {
		return f
	}
	return nil
}

// BuildFNReportEtalon пишет эталонный отчёт (12 листов) в XLSX.
func BuildFNReportEtalon(path string, o *FNOptions) error {
	f := excelize.NewFile()
	defer f.Close()
	st, err := makeStyles(f)
	if err != nil {
		return err
	}
	sheets := []string{"Общие сведения", "Деятельность", "рез.нерез.", "Продажа", "Покупка",
		"RUB", "Обмен ВА-ВА", "Торги - Общие сведения", "Торги - Деятельность",
		"нерезид", "Торги - Сделки", "Расчёт прибыли"}
	for i, name := range sheets {
		if i == 0 {
			if err := f.SetSheetName("Sheet1", name); err != nil {
				return err
			}
			continue
		}
		if _, err := f.NewSheet(name); err != nil {
			return err
		}
	}

	rubLast := 2 + len(o.monthDays()) - 1
	if rubLast < 2 {
		rubLast = 2
	}

	if err := fillGeneral(f, st, o); err != nil {
		return err
	}
	saleTot, saleLast := fillSaleSheet(f, st, o, rubLast)
	buyTot, buyLast := fillBuySheet(f, st, o, rubLast)
	if err := fillDealsActivity(f, st, o, saleTot, saleLast, buyTot, buyLast); err != nil {
		return err
	}
	if err := fillResNerez(f, st, o); err != nil {
		return err
	}
	if err := fillRUB(f, st, o); err != nil {
		return err
	}
	if err := fillExchange(f, st); err != nil {
		return err
	}
	if err := fillTorgiGeneral(f, st); err != nil {
		return err
	}
	if err := fillTorgiActivity(f, st); err != nil {
		return err
	}
	if err := fillNerezid(f, st); err != nil {
		return err
	}
	if err := fillTorgiDeals(f, st); err != nil {
		return err
	}
	if err := fillProfit(f, st, o, saleTot, saleLast, buyTot, buyLast); err != nil {
		return err
	}
	f.SetActiveSheet(0)
	return f.SaveAs(path)
}

// ─── Листы ────────────────────────────────────────────────────────────────────

func put(f *excelize.File, sheet string, col, row int, v any) {
	cell, _ := excelize.CoordinatesToCellName(col, row)
	switch x := v.(type) {
	case nil:
		return
	case string:
		if x == "" {
			return
		}
		if strings.HasPrefix(x, "=") { // формула
			_ = f.SetCellFormula(sheet, cell, x[1:])
			return
		}
		_ = f.SetCellValue(sheet, cell, x)
	default:
		_ = f.SetCellValue(sheet, cell, v)
	}
}

func styleRange(f *excelize.File, sheet string, c1, r1, c2, r2, id int) {
	from, _ := excelize.CoordinatesToCellName(c1, r1)
	to, _ := excelize.CoordinatesToCellName(c2, r2)
	_ = f.SetCellStyle(sheet, from, to, id)
}

func fillGeneral(f *excelize.File, st *styles, o *FNOptions) error {
	sheet := "Общие сведения"
	put(f, sheet, 11, 1, "Приложение 1/о")
	put(f, sheet, 1, 2, "Ежемесячный оперативный отчет операторов обмена виртуальных активов")
	put(f, sheet, 1, 3, "Общие сведения")
	put(f, sheet, 1, 4, "№")
	put(f, sheet, 2, 4, "Наименование показателя")
	put(f, sheet, 3, 4, "Расшифровка")
	g := func(k string) string { return o.Settings[k] }
	rows := [][3]string{
		{"1", "Наименование субъекта", g("full_name")},
		{"2", "Номер и дата выдачи лицензии", g("license")},
		{"3", "Местонахождение", g("address")},
		{"4", " Идентификационный налоговый номер (ИНН) налогоплательщика", g("inn")},
		{"5", "Управление ГНС", ""},
		{"6", "Контактная информация поставщиков услуг виртуальных активов", ""},
		{"6.1.", "телефон", ""},
		{"6.2.", "e-mail", ""},
		{"6.3.", "веб-сайт", ""},
		{"7", "Руководитель (ФИО)", g("director_name")},
		{"7.1.", "Контактные данные руководителя, мобильный телефон, e-mail", ""},
		{"8", "Главный бухгалтер (ФИО/ наименование организации, оказывающей услуги)", ""},
		{"8.1.", "Контактные данные главного бухгалтера/организации", ""},
		{"9", "Текущие расчетные счета. Банковские реквизиты", bankLine(o.Settings)},
		{"10", "Счета за границей. Наименование, адрес банка", ""},
		{"11", "Электронные кошельки", g("wallet")},
		{"12", "Учредители (участники)", ""},
		{"13", "Бенефициары", ""},
		{"14", "Обособленные структурные подразделения", "нет"},
		{"15", "Юридические лица, учредителем (участником) которых является субъект", "нет"},
		{"16", "Дата государственной регистрации изменений", ""},
		{"17", "Сведения о реорганизации в отчетном периоде", "нет"},
	}
	r := 5
	for _, row := range rows {
		put(f, sheet, 1, r, row[0])
		put(f, sheet, 2, r, row[1])
		put(f, sheet, 3, r, row[2])
		r++
	}
	styleRange(f, sheet, 1, 4, 3, 4, st.header)
	styleRange(f, sheet, 1, 5, 3, r-1, st.cell)
	put(f, sheet, 1, r+1, "Руководитель")
	put(f, sheet, 2, r+2, "(фамилия, инициалы)")
	put(f, sheet, 3, r+2, "подпись, печать")
	put(f, sheet, 1, r+3, "М.П.")
	put(f, sheet, 1, r+5, "Главный бухгалтер")
	put(f, sheet, 2, r+6, "(фамилия, инициалы)")
	put(f, sheet, 3, r+6, "подпись")
	for i, w := range []float64{6, 60, 70} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

func bankLine(s map[string]string) string {
	if s["bank_name"] == "" && s["bank_account"] == "" {
		return ""
	}
	return strings.TrimSpace(s["bank_name"] + " " + s["bank_account"] + " БИК " + s["bank_bik"])
}

// ─── Продажа (откупки; клиенты/поставщики продают нам) ───────────────────────

func fillSaleSheet(f *excelize.File, st *styles, o *FNOptions, rubLast int) (totRow, lastRow int) {
	sheet := "Продажа"
	put(f, sheet, 11, 1, "Приложение 4/о")
	put(f, sheet, 1, 2, "Отчет по продаже виртуальных активов клиентами")
	put(f, sheet, 1, 3, "№")
	put(f, sheet, 2, 3, "Дата сделки")
	put(f, sheet, 3, 3, "Наименование и ИНН (для юридического лица) или Ф.И.О. и ID (для физического лица)")
	put(f, sheet, 4, 3, "Резидент/нерезидент Кыргызской Республики")
	put(f, sheet, 5, 3, "Наименование виртуального актива")
	put(f, sheet, 6, 3, "Курс обмена ВА на денежные средства")
	put(f, sheet, 7, 3, "Объём в денежных средствах (в иностранной валюте)")
	put(f, sheet, 8, 3, "Объём в денежных средствах (в сомах)")
	put(f, sheet, 9, 3, "Метод расчета (наличный/безналичный)")
	put(f, sheet, 10, 3, "Адрес электронного кошелька оператора")
	put(f, sheet, 11, 3, "Адрес электронного кошелька клиента")
	put(f, sheet, 12, 3, "Идентификация клиента KYC (да/нет)")
	put(f, sheet, 13, 3, "Объём ВА (USDT), справочно")
	_ = f.MergeCell(sheet, "A2", "N2")
	styleRange(f, sheet, 1, 3, 13, 3, st.header)

	row, n := 4, 0
	for _, t := range saleRows(o) {
		dateISO := t.date.Format("2006-01-02")
		n++
		put(f, sheet, 1, row, n)
		put(f, sheet, 2, row, dated(dateISO))
		put(f, sheet, 3, row, t.name)
		put(f, sheet, 4, row, t.resident)
		put(f, sheet, 5, row, t.va)
		put(f, sheet, 6, row, t.rate)
		put(f, sheet, 7, row, t.rub)
		if rate, exact := o.rubRate(dateISO); rate > 0 && exact {
			put(f, sheet, 8, row, fmt.Sprintf("=VLOOKUP(B%d,RUB!$A$2:$B$%d,2,FALSE)*G%d", row, rubLast, row))
		} else if rate > 0 {
			put(f, sheet, 8, row, util.Round2(t.rub*rate))
		}
		put(f, sheet, 9, row, "Безналичный")
		put(f, sheet, 10, row, o.Settings["wallet"])
		put(f, sheet, 11, row, t.wallet)
		put(f, sheet, 12, row, "Да")
		put(f, sheet, 13, row, util.Round2(t.usdt))
		styleRange(f, sheet, 1, row, 13, row, st.cell)
		styleRange(f, sheet, 2, row, 2, row, st.date)
		styleRange(f, sheet, 7, row, 8, row, st.money)
		row++
	}
	lastRow = row - 1
	put(f, sheet, 1, row, "Итого")
	styleRange(f, sheet, 1, row, 13, row, st.cell)
	styleRange(f, sheet, 1, row, 1, row, st.totalLabel)
	put(f, sheet, 7, row, fmt.Sprintf("=SUM(G4:G%d)", lastRow))
	put(f, sheet, 8, row, fmt.Sprintf("=SUM(H4:H%d)", lastRow))
	put(f, sheet, 13, row, fmt.Sprintf("=SUM(M4:M%d)", lastRow))
	styleRange(f, sheet, 7, row, 8, row, st.totalMoney)
	styleRange(f, sheet, 13, row, 13, row, st.totalMoney)
	totRow = row

	signature(f, sheet, st, row+2)
	for i, w := range []float64{5, 12, 38, 16, 14, 12, 18, 18, 15, 36, 36, 14, 18} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return totRow, lastRow
}

// ─── Покупка (продажи клиентам; клиенты покупают у нас) ──────────────────────

func fillBuySheet(f *excelize.File, st *styles, o *FNOptions, rubLast int) (totRow, lastRow int) {
	sheet := "Покупка"
	put(f, sheet, 11, 1, "Приложение 5/о")
	put(f, sheet, 1, 2, "Отчет по покупке виртуальных активов клиентами")
	put(f, sheet, 1, 3, "№")
	put(f, sheet, 2, 3, "Дата сделки")
	put(f, sheet, 3, 3, "Наименование и ИНН (для юридического лица) или Ф.И.О. и ID (для физического лица)")
	put(f, sheet, 4, 3, "Резидент/нерезидент Кыргызской Республики")
	put(f, sheet, 5, 3, "Наименование виртуального актива")
	put(f, sheet, 6, 3, "Курс обмена ВА на денежные средства")
	put(f, sheet, 7, 3, "Объём в денежных средствах (в иностранной валюте)")
	put(f, sheet, 8, 3, "Объём в денежных средствах (в сомах)")
	put(f, sheet, 9, 3, "Метод расчета (наличный/безналичный)")
	put(f, sheet, 10, 3, "Адрес электронного кошелька оператора")
	put(f, sheet, 11, 3, "Адрес электронного кошелька клиента")
	put(f, sheet, 12, 3, "Идентификация клиента KYC (да/нет)")
	put(f, sheet, 13, 3, "Объём ВА (USDT), справочно")
	_ = f.MergeCell(sheet, "A2", "N2")
	styleRange(f, sheet, 1, 3, 13, 3, st.header)

	row, n := 4, 0
	for _, t := range buyRows(o) {
		dateISO := t.date.Format("2006-01-02")
		n++
		put(f, sheet, 1, row, n)
		put(f, sheet, 2, row, dated(dateISO))
		put(f, sheet, 3, row, t.name)
		put(f, sheet, 4, row, t.resident)
		put(f, sheet, 5, row, t.va)
		put(f, sheet, 6, row, t.rate)
		put(f, sheet, 7, row, t.rub)
		if rate, exact := o.rubRate(dateISO); rate > 0 && exact {
			put(f, sheet, 8, row, fmt.Sprintf("=VLOOKUP(B%d,RUB!$A$2:$B$%d,2,FALSE)*G%d", row, rubLast, row))
		} else if rate > 0 {
			put(f, sheet, 8, row, util.Round2(t.rub*rate))
		}
		put(f, sheet, 9, row, "Безналичный")
		put(f, sheet, 10, row, o.Settings["wallet"])
		put(f, sheet, 11, row, t.wallet)
		put(f, sheet, 12, row, "Да")
		put(f, sheet, 13, row, util.Round2(t.usdt))
		styleRange(f, sheet, 1, row, 13, row, st.cell)
		styleRange(f, sheet, 2, row, 2, row, st.date)
		styleRange(f, sheet, 7, row, 8, row, st.money)
		row++
	}
	lastRow = row - 1
	put(f, sheet, 1, row, "Итого")
	styleRange(f, sheet, 1, row, 13, row, st.cell)
	styleRange(f, sheet, 1, row, 1, row, st.totalLabel)
	put(f, sheet, 7, row, fmt.Sprintf("=SUM(G4:G%d)", lastRow))
	put(f, sheet, 8, row, fmt.Sprintf("=SUM(H4:H%d)", lastRow))
	put(f, sheet, 13, row, fmt.Sprintf("=SUM(M4:M%d)", lastRow))
	styleRange(f, sheet, 7, row, 8, row, st.totalMoney)
	styleRange(f, sheet, 13, row, 13, row, st.totalMoney)
	totRow = row

	signature(f, sheet, st, row+2)
	for i, w := range []float64{5, 12, 38, 16, 14, 12, 18, 18, 15, 36, 36, 14, 18} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return totRow, lastRow
}

// ─── Деятельность ─────────────────────────────────────────────────────────────

func fillDealsActivity(f *excelize.File, st *styles, o *FNOptions, saleTot, saleLast, buyTot, buyLast int) error {
	sheet := "Деятельность"
	put(f, sheet, 3, 1, "Приложение 2/о")
	put(f, sheet, 1, 2, "Общие сведения по деятельности")
	put(f, sheet, 1, 3, "№")
	put(f, sheet, 2, 3, "Наименование показателя")
	put(f, sheet, 3, 3, "Расшифровка")
	rows := [][2]string{
		{"1", "Финансовые показатели:"},
		{"1.1", "Совокупные активы"},
		{"1.2", "Совокупный собственный капитал"},
		{"1.3", "Обязательства"},
		{"1.4", "Чистая прибыль"},
		{"1.5", "Уплаченные налоги по видам (сумма, дата, назначение платежа)"},
		{"1.6", "Уставный капитал"},
		{"2", "Количество клиентов:"},
		{"2.1", "Физические лица"},
		{"2.2", "Юридические лица"},
		{"2.3", "Количество активных клиентов"},
		{"3", "Общий количество транзакций (сделок)"},
		{"4", "Общий объем операций (сделок) по видам оказываемых услуг/сделок"},
		{"4.1", "Покупка виртуальных активов"},
		{"4.2", "Продажа виртуальных активов"},
		{"4.3", "Обмен между виртуальными активами;"},
		{"5", "Внутренний контроль"},
		{"5.1", "Количество проверенных клиентов (KYC)"},
		{"5.2", "Количество отказов по AML"},
		{"5.3", "Количество подозрительных операций"},
		{"5.4", "Количество сообщений в ГСФР"},
	}
	r := 4
	for _, row := range rows {
		put(f, sheet, 1, r, row[0])
		put(f, sheet, 2, r, row[1])
		r++
	}
	styleRange(f, sheet, 1, 3, 3, 3, st.header)
	styleRange(f, sheet, 1, 4, 3, r-1, st.cell)

	legal := len(o.Companies)
	put(f, sheet, 3, 5, "")
	put(f, sheet, 3, 7, "")
	put(f, sheet, 3, 8, "='Расчёт прибыли'!C16")
	put(f, sheet, 3, 9, "")
	put(f, sheet, 3, 10, "")
	put(f, sheet, 3, 12, "=C13+C14")
	put(f, sheet, 3, 13, "='рез.нерез.'!E6+'рез.нерез.'!L6")
	put(f, sheet, 3, 14, legal)
	put(f, sheet, 3, 15, "=C13")
	put(f, sheet, 3, 16, fmt.Sprintf("=Продажа!A%d+Покупка!A%d+'Обмен ВА-ВА'!A12", saleLast, buyLast))
	put(f, sheet, 3, 17, "=C18+C19+C20")
	put(f, sheet, 3, 18, fmt.Sprintf("=Покупка!H%d", buyTot))
	put(f, sheet, 3, 19, fmt.Sprintf("=Продажа!H%d", saleTot))
	put(f, sheet, 3, 20, "='Обмен ВА-ВА'!L15")
	put(f, sheet, 3, 22, legal)
	put(f, sheet, 3, 23, 0)
	put(f, sheet, 3, 24, 0)
	put(f, sheet, 3, 25, 0)

	put(f, sheet, 1, r+2, "Руководитель")
	put(f, sheet, 2, r+3, "(фамилия, инициалы)")
	put(f, sheet, 3, r+3, "подпись, печать")
	put(f, sheet, 1, r+4, "М.П.")
	put(f, sheet, 1, r+6, "Главный бухгалтер")
	put(f, sheet, 2, r+7, "(фамилия, инициалы)")
	put(f, sheet, 3, r+7, "подпись")
	for i, w := range []float64{6, 60, 34, 30} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

// ─── рез.нерез. / нерезид ────────────────────────────────────────────────────

func matrixHeader(f *excelize.File, st *styles, sheet string) {
	put(f, sheet, 5, 3, "РФ")
	put(f, sheet, 6, 3, "РК")
	put(f, sheet, 7, 3, "РТ")
	put(f, sheet, 8, 3, "Туркменистан")
	put(f, sheet, 9, 3, "КНР")
	put(f, sheet, 10, 3, "США")
	put(f, sheet, 11, 3, "ЕС")
	put(f, sheet, 12, 3, "другие")
	put(f, sheet, 5, 4, "(Россия)")
	put(f, sheet, 6, 4, "(Казахстан)")
	put(f, sheet, 7, 4, "(Таджикистан)")
	put(f, sheet, 8, 4, "(Туркменистан)")
	styleRange(f, sheet, 5, 3, 12, 4, st.header)
}

func fillResNerez(f *excelize.File, st *styles, o *FNOptions) error {
	sheet := "рез.нерез."
	put(f, sheet, 11, 1, "Приложение 3/о")
	put(f, sheet, 1, 2, "Информация по нерезидентам")
	matrixHeader(f, st, sheet)
	put(f, sheet, 1, 5, "1")
	put(f, sheet, 2, 5, "Общее количество клиентов")
	put(f, sheet, 2, 6, "Из них")
	put(f, sheet, 3, 6, "Физические лица")
	put(f, sheet, 3, 7, "Юридические лица")
	put(f, sheet, 1, 8, "2")
	put(f, sheet, 2, 8, "Общее количество новых клиентов")
	put(f, sheet, 2, 9, "Из них")
	put(f, sheet, 3, 9, "Физические лица")
	put(f, sheet, 3, 10, "Юридические лица")
	for c := 5; c <= 12; c++ {
		col, _ := excelize.ColumnNumberToName(c)
		put(f, sheet, c, 5, fmt.Sprintf("=%s6+%s7", col, col))
		put(f, sheet, c, 6, 0)
		put(f, sheet, c, 7, 0)
		put(f, sheet, c, 8, 0)
		put(f, sheet, c, 9, 0)
		put(f, sheet, c, 10, 0)
	}
	put(f, sheet, 9, 11, "Гонконг")
	put(f, sheet, 12, 11, "беларусь и другие")
	put(f, sheet, 1, 13, "Руководитель")
	put(f, sheet, 2, 14, "(фамилия, инициалы)")
	put(f, sheet, 5, 14, "подпись, печать")
	put(f, sheet, 1, 15, "М.П.")
	put(f, sheet, 1, 17, "Главный бухгалтер")
	put(f, sheet, 2, 18, "(фамилия, инициалы)")
	put(f, sheet, 5, 18, "подпись")
	for i, w := range []float64{8, 34, 26, 14, 12, 12, 14, 14, 12, 12, 10, 18} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

// ─── RUB (курсы НБКР по дням) ────────────────────────────────────────────────

func fillRUB(f *excelize.File, st *styles, o *FNOptions) error {
	sheet := "RUB"
	put(f, sheet, 1, 1, "дата*")
	put(f, sheet, 2, 1, "RUB")
	put(f, sheet, 4, 1, "USD/KGS "+ruDate(o.lastDayISO()))
	put(f, sheet, 5, 1, "Курс")
	put(f, sheet, 4, 2, "USD")
	put(f, sheet, 5, 2, o.usdRate(o.lastDayISO()))
	styleRange(f, sheet, 4, 1, 5, 1, st.bold)
	r := 2
	for _, day := range o.monthDays() {
		put(f, sheet, 1, r, dated(day))
		styleRange(f, sheet, 1, r, 1, r, st.date)
		if rate, _ := o.rubRate(day); rate > 0 {
			put(f, sheet, 2, r, rate)
		}
		r++
	}
	_, _ = excelize.ColumnNumberToName(1)
	_ = f.SetColWidth(sheet, "A", "A", 12)
	_ = f.SetColWidth(sheet, "B", "B", 10)
	_ = f.SetColWidth(sheet, "D", "D", 18)
	_ = f.SetColWidth(sheet, "E", "E", 10)
	return nil
}

func ruDate(iso string) string {
	if t, err := time.Parse("2006-01-02", iso); err == nil {
		return t.Format("02.01.2006")
	}
	return iso
}

// ─── Обмен ВА-ВА (пустой шаблон, как в образце) ──────────────────────────────

func fillExchange(f *excelize.File, st *styles) error {
	sheet := "Обмен ВА-ВА"
	put(f, sheet, 1, 4, "ВА1")
	put(f, sheet, 2, 4, "ВА2")
	put(f, sheet, 3, 4, "Участника 1")
	put(f, sheet, 4, 4, "Участника 2")
	put(f, sheet, 5, 4, "Участника 1")
	put(f, sheet, 6, 4, "Участника 2")
	put(f, sheet, 7, 4, "Участника 1")
	put(f, sheet, 8, 4, "Участника 2")
	put(f, sheet, 9, 4, "ВА1")
	put(f, sheet, 10, 4, "ВА2")
	put(f, sheet, 11, 4, "в иностранной валюте")
	put(f, sheet, 12, 4, "в сомах")
	put(f, sheet, 13, 4, "в иностранной валюте")
	put(f, sheet, 14, 4, "в сомах")
	put(f, sheet, 15, 4, "Участника 1")
	put(f, sheet, 16, 4, "Участника 2")
	put(f, sheet, 17, 4, "Участника 1")
	put(f, sheet, 18, 4, "Участника 2")
	put(f, sheet, 19, 4, "Участника 1")
	put(f, sheet, 20, 4, "Участника 2")
	styleRange(f, sheet, 1, 4, 20, 4, st.header)
	put(f, sheet, 2, 15, "Итого")
	styleRange(f, sheet, 2, 15, 2, 15, st.totalLabel)
	put(f, sheet, 11, 15, "=SUM(K5:K12)")
	put(f, sheet, 12, 15, "=SUM(L5:L12)")
	put(f, sheet, 13, 15, "=SUM(M5:M12)")
	put(f, sheet, 14, 15, "=SUM(N5:N12)")
	styleRange(f, sheet, 11, 15, 14, 15, st.totalMoney)
	for i := 1; i <= 20; i++ {
		col, _ := excelize.ColumnNumberToName(i)
		_ = f.SetColWidth(sheet, col, col, 16)
	}
	return nil
}

// ─── Торги (Приложения 1/б–4/б) — пустые шаблоны ─────────────────────────────

func fillTorgiGeneral(f *excelize.File, st *styles) error {
	sheet := "Торги - Общие сведения"
	put(f, sheet, 3, 1, "Приложение 1/б")
	put(f, sheet, 1, 2, "Ежемесячный оперативный отчет операторов торгов виртуальных активов")
	put(f, sheet, 1, 3, "Общие сведения")
	put(f, sheet, 1, 4, "№")
	put(f, sheet, 2, 4, "Наименование показателя")
	put(f, sheet, 3, 4, "Расшифровка")
	labels := [][2]string{
		{"1", "Наименование субъекта"},
		{"2", "Номер и дата выдачи лицензии"},
		{"3", "Местонахождение"},
		{"4", " Идентификационный налоговый номер (ИНН) налогоплательщика"},
		{"5", "Управление ГНС"},
		{"6", "Контактная информация поставщиков услуг виртуальных активов"},
		{"6.1.", "телефон"},
		{"6.2.", "e-mail"},
		{"6.3.", "веб-сайт"},
		{"7", "Руководитель (ФИО)"},
		{"7.1.", "Контактные данные руководителя, мобильный телефон, e-mail"},
		{"8", "Главный бухгалтер (ФИО/ наименование организации, оказывающей услуги)"},
		{"8.1.", "Контактные данные главного бухгалтера/организации, оказывающей услуги"},
		{"9", "Текущий расчетный счет. Банковские реквизиты"},
		{"10", "Счета за границей. Наименование, адрес банка и иной кредитно-финансовой организации"},
		{"11", "Электронные кошельки: № электронного кошелька, валюта, наименование субъекта"},
		{"12", "Учредители (участники). Наименование/ФИО учредителей (участников), размер доли"},
		{"13", "Бенефициары. ФИО, мобильный телефон, e-mail бенефициарных владельцев"},
		{"14", "Наименования, местонахождения обособленных структурных подразделений"},
		{"15", "Наименования, местонахождения юридических лиц, учредителем (участником) которых является субъект"},
		{"16", "Дата (даты) государственной регистрации изменений и (или) дополнений"},
		{"17", "Сведения о реорганизации в отчетном периоде: форма реорганизации, дата"},
	}
	r := 5
	for _, row := range labels {
		put(f, sheet, 1, r, row[0])
		put(f, sheet, 2, r, row[1])
		put(f, sheet, 3, r, "1.  …..")
		r++
	}
	styleRange(f, sheet, 1, 4, 3, 4, st.header)
	styleRange(f, sheet, 1, 5, 3, r-1, st.cell)
	put(f, sheet, 1, r+1, "Руководитель")
	put(f, sheet, 2, r+2, "(фамилия, инициалы)")
	put(f, sheet, 3, r+2, "подпись, печать")
	put(f, sheet, 1, r+3, "М.П.")
	put(f, sheet, 1, r+5, "Главный бухгалтер")
	put(f, sheet, 2, r+6, "(фамилия, инициалы)")
	put(f, sheet, 3, r+6, "подпись")
	for i, w := range []float64{6, 60, 40} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

func fillTorgiActivity(f *excelize.File, st *styles) error {
	sheet := "Торги - Деятельность"
	put(f, sheet, 3, 1, "Приложение 2/б")
	put(f, sheet, 1, 2, "Общие сведения по деятельности")
	put(f, sheet, 1, 3, "№")
	put(f, sheet, 2, 3, "Наименование показателя")
	put(f, sheet, 3, 3, "Расшифровка")
	labels := [][2]string{
		{"1", "Финансовые показатели:"},
		{"1.1", "Совокупные активы"},
		{"1.2", "Совокупный собственный капитал"},
		{"1.3", "Обязательства"},
		{"1.4", "Чистая прибыль"},
		{"1.5", "Уплаченные налоги по видам (сумма, дата, назначение платежа)"},
		{"1.6", "Уставный капитал"},
		{"2", "Количество клиентов:"},
		{"2.1", "Физические лица"},
		{"2.2", "Юридические лица"},
		{"2.3", "Количество активных клиентов"},
		{"3", "Общее количество транзакций"},
		{"4", "Общий объем операций (сделок) по видам оказываемых услуг/сделок:"},
		{"4.1.", "покупка виртуальных активов"},
		{"4.2.", "продажа виртуальных активов"},
		{"4.3.", "обмен между виртуальными активами;"},
		{"4.4", "хранение, управление и контроль виртуальных активов"},
		{"4.5", "оказание финансовых услуг, связанных с первичным размещением и (или) продажей"},
		{"4.6", "эмиссия (выпуск) и первичное размещение виртуальных активов"},
		{"4.7", "перевод виртуальных активов"},
		{"5.", "Внутренний контроль"},
		{"5.1", "Количество проверенных клиентов (KYC)"},
		{"5.2", "Количество отказов по AML"},
		{"5.3", "Количество подозрительных операций"},
		{"5.4", "Количество сообщений в ГСФР"},
		{"6.", "Листинг и делистинг виртуальных активов"},
		{"6.1", "Количество виртуальных активов, находящихся в листинге"},
		{"6.2", "Количество виртуальных активов, добавленных в листинг"},
		{"6.3", "Количество виртуальных активов, исключенных из листинга (делистинг)"},
		{"6.4", "Объем торгов по находящимся в листинге виртуальным активам"},
		{"6.5", "Объем торгов по виртуальным активам, исключенным из листинга"},
	}
	r := 4
	for _, row := range labels {
		put(f, sheet, 1, r, row[0])
		put(f, sheet, 2, r, row[1])
		put(f, sheet, 3, r, "")
		r++
	}
	styleRange(f, sheet, 1, 3, 3, 3, st.header)
	styleRange(f, sheet, 1, 4, 3, r-1, st.cell)
	put(f, sheet, 1, r+1, "Руководитель")
	put(f, sheet, 2, r+2, "(фамилия, инициалы)")
	put(f, sheet, 3, r+2, "подпись, печать")
	put(f, sheet, 1, r+3, "М.П.")
	put(f, sheet, 1, r+5, "Главный бухгалтер")
	put(f, sheet, 2, r+6, "(фамилия, инициалы)")
	put(f, sheet, 3, r+6, "подпись")
	for i, w := range []float64{6, 70, 30} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

func fillNerezid(f *excelize.File, st *styles) error {
	sheet := "нерезид"
	put(f, sheet, 11, 1, "Приложение 3/б")
	put(f, sheet, 1, 2, "Информация по нерезидентам")
	matrixHeader(f, st, "нерезид")
	put(f, sheet, 1, 5, "1")
	put(f, sheet, 2, 5, "Общее количество клиентов")
	put(f, sheet, 2, 6, "Из них")
	put(f, sheet, 3, 6, "Физические лица")
	put(f, sheet, 3, 7, "Юридические лица")
	put(f, sheet, 1, 8, "2")
	put(f, sheet, 2, 8, "Общее количество новых клиентов")
	put(f, sheet, 2, 9, "Из них")
	put(f, sheet, 3, 9, "Физические лица")
	put(f, sheet, 3, 10, "Юридические лица")
	for c := 5; c <= 12; c++ {
		col, _ := excelize.ColumnNumberToName(c)
		put(f, sheet, c, 5, fmt.Sprintf("=%s6+%s7", col, col))
		for rr := 6; rr <= 10; rr++ {
			put(f, sheet, c, rr, 0)
		}
	}
	put(f, sheet, 1, 13, "Руководитель")
	put(f, sheet, 2, 14, "(фамилия, инициалы)")
	put(f, sheet, 5, 14, "подпись, печать")
	put(f, sheet, 1, 15, "М.П.")
	put(f, sheet, 1, 17, "Главный бухгалтер")
	put(f, sheet, 2, 18, "(фамилия, инициалы)")
	put(f, sheet, 5, 18, "подпись")
	for i, w := range []float64{8, 34, 26, 14, 12, 12, 14, 14, 12, 12, 10, 18} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

func fillTorgiDeals(f *excelize.File, st *styles) error {
	sheet := "Торги - Сделки"
	put(f, sheet, 17, 1, "Приложение 4/б")
	put(f, sheet, 1, 2, "Отчет операторам торгов виртуальных активов")
	put(f, sheet, 1, 3, "№")
	put(f, sheet, 2, 3, "Дата сделки")
	put(f, sheet, 3, 3, "Участник 1")
	put(f, sheet, 6, 3, "Участник 2")
	put(f, sheet, 9, 3, "Курс ВА на денежные средства")
	put(f, sheet, 11, 3, "Объём сделки")
	put(f, sheet, 13, 3, "Адрес электронного кошелька оператора")
	put(f, sheet, 15, 3, "Адрес электронного кошелька")
	put(f, sheet, 17, 3, "Идентификация клиента KYC (да/нет)")
	put(f, sheet, 3, 4, "Наименование и ИНН/ Ф.И.О и ID")
	put(f, sheet, 4, 4, "Наименование и ИНН/ Ф.И.О и ID бенефициара (если есть)")
	put(f, sheet, 5, 4, "Резидент/нерезидент Кыргызской Республики")
	put(f, sheet, 6, 4, "Наименование и ИНН/ Ф.И.О и ID")
	put(f, sheet, 7, 4, "Наименование и ИНН/ Ф.И.О и ID бенефициара (если есть)")
	put(f, sheet, 8, 4, "Резидент/нерезидент Кыргызской Республики")
	put(f, sheet, 9, 4, "ВА1")
	put(f, sheet, 10, 4, "ВА2")
	put(f, sheet, 11, 4, "в иностранной валюте")
	put(f, sheet, 12, 4, "в сомах")
	put(f, sheet, 13, 4, "Участника 1")
	put(f, sheet, 14, 4, "Участника 2")
	put(f, sheet, 15, 4, "Участника 1")
	put(f, sheet, 16, 4, "Участника 2")
	put(f, sheet, 17, 4, "Участника 1")
	put(f, sheet, 18, 4, "Участника 2")
	styleRange(f, sheet, 1, 3, 18, 4, st.header)
	for i, n := range []string{"1", "2", "3", "4"} {
		put(f, sheet, 1, 5+i, n)
	}
	put(f, sheet, 2, 9, "Итого")
	styleRange(f, sheet, 1, 5, 18, 9, st.cell)
	put(f, sheet, 2, 11, "Руководитель")
	put(f, sheet, 3, 12, "(фамилия, инициалы)")
	put(f, sheet, 6, 12, "подпись, печать")
	put(f, sheet, 2, 13, "М.П.")
	put(f, sheet, 2, 15, "Главный бухгалтер")
	put(f, sheet, 3, 16, "(фамилия, инициалы)")
	put(f, sheet, 6, 16, "подпись")
	_ = f.MergeCell(sheet, "C3", "E3")
	_ = f.MergeCell(sheet, "F3", "H3")
	_ = f.MergeCell(sheet, "I3", "J3")
	_ = f.MergeCell(sheet, "K3", "L3")
	_ = f.MergeCell(sheet, "M3", "N3")
	_ = f.MergeCell(sheet, "O3", "P3")
	_ = f.MergeCell(sheet, "Q3", "R3")
	_ = f.MergeCell(sheet, "C4", "E4")
	_ = f.MergeCell(sheet, "F4", "H4")
	_ = f.MergeCell(sheet, "I4", "J4")
	_ = f.MergeCell(sheet, "K4", "L4")
	_ = f.MergeCell(sheet, "M4", "N4")
	_ = f.MergeCell(sheet, "O4", "P4")
	_ = f.MergeCell(sheet, "Q4", "R4")
	for i, w := range []float64{6, 12, 30, 30, 18, 30, 30, 18, 10, 10, 16, 16, 22, 22, 22, 22, 14, 14} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

// ─── Расчёт прибыли ──────────────────────────────────────────────────────────

func fillProfit(f *excelize.File, st *styles, o *FNOptions, saleTot, saleLast, buyTot, buyLast int) error {
	sheet := "Расчёт прибыли"
	put(f, sheet, 1, 1, "Расчёт чистой прибыли за "+monthLabelRu(o.Month)+" (по листам «Продажа» и «Покупка»)")
	_ = f.MergeCell(sheet, "A1", "D1")
	styleRange(f, sheet, 1, 1, 1, 1, st.bold)
	put(f, sheet, 1, 3, "Показатель")
	put(f, sheet, 2, 3, "₽ / USDT")
	put(f, sheet, 3, 3, "сом")
	put(f, sheet, 4, 3, "Как считали")
	styleRange(f, sheet, 1, 3, 4, 3, st.header)

	usd := o.usdRate(o.lastDayISO())

	put(f, sheet, 1, 4, "Выручка от продажи USDT клиентам (лист «Покупка»)")
	put(f, sheet, 2, 4, fmt.Sprintf("=Покупка!G%d", buyTot))
	put(f, sheet, 3, 4, fmt.Sprintf("=Покупка!H%d", buyTot))
	put(f, sheet, 4, 4, "USDT "+util.RU(sumUSDT(o.sellDeals())+sumExtra(o.ExtraBuy), 2)+" справочно")
	put(f, sheet, 1, 5, "Закуплено USDT у поставщиков и клиентов (лист «Продажа»)")
	put(f, sheet, 2, 5, fmt.Sprintf("=Продажа!G%d", saleTot))
	put(f, sheet, 3, 5, fmt.Sprintf("=Продажа!H%d", saleTot))
	put(f, sheet, 4, 5, "USDT "+util.RU(sumBuyUSDT(o.Buybacks)+sumExtra(o.ExtraSale), 2)+" справочно")
	put(f, sheet, 1, 6, "Себестоимость проданных USDT")
	put(f, sheet, 3, 6, fmt.Sprintf("=Покупка!M%d*(Продажа!H%d/Продажа!M%d)", buyTot, saleTot, saleTot))
	put(f, sheet, 4, 6, "проданные USDT × средняя цена закупки")
	put(f, sheet, 1, 7, "Валовая прибыль от операций с ВА")
	put(f, sheet, 3, 7, "=C4-C6")
	put(f, sheet, 4, 7, "Выручка − себестоимость")
	put(f, sheet, 1, 8, "Комиссии за обмен TRC-20 → ERC-20")
	put(f, sheet, 3, 8, 0)
	put(f, sheet, 4, 8, "операций обмена не было")
	for i, label := range []string{"Лицензия ИТ", "Комиссии банка", "Услуги сисадмина",
		"Лицензия APIC", "Прочие расходы"} {
		put(f, sheet, 1, 9+i, label)
		put(f, sheet, 4, 9+i, "по выписке — впишите (бухгалтерия)")
	}
	put(f, sheet, 1, 14, "Прибыль до налога")
	put(f, sheet, 3, 14, "=C7+C8+SUM(C9:C13)")
	put(f, sheet, 4, 14, "валовая прибыль + комиссии + прочие расходы")

	taxUSDT, refUSDT := 0.0, 0.0
	for _, d := range o.sellDeals() {
		r := profit.Compute(d)
		if r.HasBuyback {
			taxUSDT += r.Tax
			refUSDT += r.Referral
		}
	}
	if usd > 0 && refUSDT > 0 {
		put(f, sheet, 1, 13, "Реферальные вознаграждения агентам")
		put(f, sheet, 2, 13, -util.Round2(refUSDT))
		put(f, sheet, 3, 13, -util.Round2(refUSDT*usd))
		put(f, sheet, 4, 13, "20% от (ЧКД − налог) по журналу сделок")
	}
	if usd > 0 && taxUSDT > 0 {
		put(f, sheet, 1, 15, "Налог 5% (начислен от прибыли по операциям с ВА)")
		put(f, sheet, 2, 15, -util.Round2(taxUSDT))
		put(f, sheet, 3, 15, -util.Round2(taxUSDT*usd))
		put(f, sheet, 4, 15, "5% от ЧКД по журналу сделок")
	}
	put(f, sheet, 1, 16, "ЧИСТАЯ ПРИБЫЛЬ")
	put(f, sheet, 3, 16, "=C14+C15")
	styleRange(f, sheet, 1, 16, 4, 16, st.bold)
	styleRange(f, sheet, 1, 4, 4, 16, st.cell)
	styleRange(f, sheet, 2, 4, 3, 16, st.money)
	for i, w := range []float64{54, 16, 18, 46} {
		col, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, col, col, w)
	}
	return nil
}

func sumUSDT(deals []*storage.Deal) float64 {
	s := 0.0
	for _, d := range deals {
		s += d.VAAmount
	}
	return s
}

func sumExtra(rows []ExtraRow) float64 {
	s := 0.0
	for _, r := range rows {
		s += r.USDT
	}
	return s
}

func sumBuyUSDT(rows []*storage.BuybackReportRow) float64 {
	s := 0.0
	for _, b := range rows {
		s += b.USDT()
	}
	return s
}

func monthLabelRu(month string) string {
	return strings.ToLower(MonthLabel(month))
}

// signature — подписи руководителя и главного бухгалтера.
func signature(f *excelize.File, sheet string, st *styles, row int) {
	put(f, sheet, 1, row, "Руководитель")
	put(f, sheet, 2, row+1, "(фамилия, инициалы)")
	put(f, sheet, 5, row+1, "подпись, печать")
	put(f, sheet, 1, row+2, "М.П.")
	put(f, sheet, 1, row+4, "Главный бухгалтер")
	put(f, sheet, 2, row+5, "(фамилия, инициалы)")
	put(f, sheet, 5, row+5, "подпись")
}

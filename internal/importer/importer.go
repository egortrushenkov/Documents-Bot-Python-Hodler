// Package importer — разовый импорт данных из CSV: откупки и хэши сделок.
// Используется командами hodler-bot import-buybacks / import-hashes.
package importer

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"time"

	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/util"
)

// ResultBuybacks — итоги импорта откупок.
type ResultBuybacks struct {
	Added, Skipped, SuppliersWithINN int
}

// ImportBuybacks — заводит откупки из CSV:
// Дата;Поставщик;ИНН;USDT;RUB;Курс;Хэш;Заметка.
// Поставщики создаются в справочнике (с ИНН). Дубли определяются по
// дата + поставщик (без учёта кавычек/регистра) + сумма и пропускаются —
// поэтому повторный запуск безопасен и дозаводит только недостающие откупки.
func ImportBuybacks(ctx context.Context, st *storage.Store, path string, dry, force bool) (ResultBuybacks, error) {
	var res ResultBuybacks
	rows, err := readCSV(path)
	if err != nil {
		return res, err
	}
	// существующие откупки по месяцам (для защиты от дублей)
	existing := map[string][]*storage.Buyback{}
	for _, rec := range rows {
		if len(rec) < 6 {
			continue
		}
		iso, _ := normDate(rec[0])
		if len(iso) < 7 {
			continue
		}
		month := iso[:7]
		if _, ok := existing[month]; ok {
			continue
		}
		list, err := st.BuybacksForMonth(ctx, month)
		if err != nil {
			return res, err
		}
		existing[month] = list
	}
	for _, rec := range rows {
		if len(rec) < 6 {
			continue
		}
		iso, ru := normDate(rec[0])
		if iso == "" {
			continue
		}
		supplier := strings.TrimSpace(rec[1])
		inn := strings.TrimSpace(rec[2])
		usdt := util.ToFloat(rec[3])
		rub := util.ToFloat(rec[4])
		rate := util.ToFloat(rec[5])
		hash := ""
		note := ""
		if len(rec) > 6 {
			hash = strings.TrimSpace(rec[6])
		}
		if len(rec) > 7 {
			note = strings.TrimSpace(rec[7])
		}
		if supplier == "" || rub <= 0 || rate <= 0 {
			continue
		}
		// дубль: та же дата, поставщик (без кавычек/регистра) и сумма
		dup := false
		if !force {
			for _, b := range existing[iso[:7]] {
				if b.BuyDateISO == iso && normName(b.SupplierName) == normName(supplier) &&
					sameAmount(b.RubAmount, rub) {
					dup = true
					break
				}
			}
		}
		if dup {
			res.Skipped++
			continue
		}
		if !dry {
			sid, err := st.UpsertSupplier(ctx, supplier, inn, "", "")
			if err != nil {
				return res, err
			}
			if inn != "" {
				res.SuppliersWithINN++
			}
			b := &storage.Buyback{
				BuyDate: ru, BuyDateISO: iso,
				SupplierID:   sql.NullInt64{Int64: sid, Valid: true},
				SupplierName: supplier, RubAmount: rub, Rate: rate, FeePercent: 0.05,
				UsdtAmount: usdt, TXHash: hash, Note: note, CreatedBy: "import",
			}
			if _, err := st.AddBuyback(ctx, b, nil); err != nil {
				return res, err
			}
			existing[iso[:7]] = append(existing[iso[:7]], b)
		}
		res.Added++
	}
	return res, nil
}

// ResultDeals — итоги импорта сделок.
type ResultDeals struct {
	Added, Skipped, CompaniesCreated int
}

// ImportDeals — заводит исторические сделки продажи (до запуска бота) из CSV:
// Дата;Клиент;ИНН;USDT;RUB;Курс;Хэш;Заметка
// Сделки создаются завершёнными (оплата, USDT, акт = дата сделки), клиент
// находится по названию без учёта кавычек/регистра или создаётся.
// Дубли (дата + клиент + сумма) пропускаются.
func ImportDeals(ctx context.Context, st *storage.Store, path string, dry bool) (ResultDeals, error) {
	var res ResultDeals
	rows, err := readCSV(path)
	if err != nil {
		return res, err
	}
	companies, err := st.Companies(ctx)
	if err != nil {
		return res, err
	}
	findCompany := func(name string) *storage.Company {
		for _, c := range companies {
			if normName(c.FullName) == normName(name) || normName(c.ShortName) == normName(name) {
				return c
			}
		}
		return nil
	}
	// существующие сделки по месяцам
	existing := map[string][]*storage.Deal{}
	loadMonth := func(month string) ([]*storage.Deal, error) {
		if list, ok := existing[month]; ok {
			return list, nil
		}
		list, err := st.DealsForMonth(ctx, month)
		if err != nil {
			return nil, err
		}
		existing[month] = list
		return list, nil
	}
	settings, _ := st.Settings(ctx)
	for _, rec := range rows {
		if len(rec) < 6 {
			continue
		}
		iso, ru := normDate(rec[0])
		if iso == "" {
			continue
		}
		clientName := strings.TrimSpace(rec[1])
		inn := strings.TrimSpace(rec[2])
		usdt := util.ToFloat(rec[3])
		rub := util.ToFloat(rec[4])
		rate := strings.TrimSpace(rec[5])
		hash := ""
		if len(rec) > 6 {
			hash = strings.TrimSpace(rec[6])
		}
		if clientName == "" || usdt <= 0 || rub <= 0 {
			continue
		}
		list, err := loadMonth(iso[:7])
		if err != nil {
			return res, err
		}
		dup := false
		for _, d := range list {
			if d.DealDateISO == iso && normName(d.ClientName) == normName(clientName) &&
				sameAmount(d.FiatAmount, rub) {
				dup = true
				break
			}
		}
		if dup {
			res.Skipped++
			continue
		}
		if !dry {
			company := findCompany(clientName)
			var companyID sql.NullInt64
			fullName, clientINN := clientName, inn
			if company != nil {
				companyID = sql.NullInt64{Int64: company.ID, Valid: true}
				fullName, clientINN = company.FullName, company.INN
			} else {
				id, err := st.AddCompany(ctx, map[string]string{
					"full_name": clientName, "short_name": clientName,
					"inn": inn, "resident": "Резидент",
				})
				if err != nil {
					return res, err
				}
				companyID = sql.NullInt64{Int64: id, Valid: true}
				res.CompaniesCreated++
				companies, _ = st.Companies(ctx)
			}
			txs := "[]"
			if hash != "" {
				txs = fmt.Sprintf(`[{"va_amount":%q,"tx_hash":%q}]`, util.Num(usdt), hash)
			}
			d := &storage.Deal{
				ActType: "sell", DealNumber: "",
				DealDate: ru, DealDateISO: iso, ExecutionDate: ru,
				CompanyID: companyID, ClientName: fullName, ClientINN: clientINN,
				ClientResident: "Резидент", VAType: "USDT", Network: "TRC-20",
				VAAmount: usdt, FiatAmount: rub, FiatCurrency: "RUB",
				ExchangeRate: rate, OperatorWallet: settings["wallet"],
				Transactions: txs, Status: "active", Version: 1, CreatedBy: "import",
				PaidAt: iso, PaidAmount: rub, PaidNote: "историческая сделка (до бота)",
				USDTAt: iso, ActAt: iso, TaxPercent: 5, FeePercent: 0.05,
			}
			if _, err := st.AddDeal(ctx, d); err != nil {
				return res, err
			}
			existing[iso[:7]] = append(existing[iso[:7]], d)
		}
		res.Added++
	}
	return res, nil
}

// ResultHashes — итоги импорта хэшей.
type ResultHashes struct {
	Deals, Buybacks, NotFound, Closed int
	Unmatched                         []string // строки CSV, которым не нашлось сделки/откупки
}

// ImportHashes — массово проставляет хэши:
// сначала в сделки (по номеру+дате, затем по клиенту+сумме),
// затем в откупки (дата+поставщик+сумма).
// closeDeals — совпавшие сделки закрыть: проставить недостающие этапы
// (оплата получена, USDT отправлен, акт) датой сделки.
// CSV: Дата;Тип;Контрагент;Заявка;USDT;RUB;Курс;Хэш (TxID);Источник хэша
func ImportHashes(ctx context.Context, st *storage.Store, path string, dry, closeDeals bool) (ResultHashes, error) {
	var res ResultHashes
	rows, err := readCSV(path)
	if err != nil {
		return res, err
	}
	monthDeals := map[string][]*storage.Deal{}
	monthBbs := map[string][]*storage.BuybackReportRow{}
	for _, rec := range rows {
		if len(rec) < 8 {
			continue
		}
		iso, _ := normDate(rec[0])
		hash := strings.TrimSpace(rec[7])
		if iso == "" {
			continue
		}
		// хэш есть — проставим; строки без хэша тоже обрабатываем, чтобы
		// закрыть совпавшие сделки (у части сделок хэш неизвестен)
		hasHash := hash != "" && hash != "-" && len(hash) >= 40
		if !hasHash && !closeDeals {
			continue
		}
		month := iso[:7]
		if _, ok := monthDeals[month]; !ok {
			ds, _ := st.DealsForMonth(ctx, month)
			monthDeals[month] = ds
			bbs, _ := st.BuybacksForReportMonth(ctx, month)
			monthBbs[month] = bbs
		}
		no := strings.TrimSpace(rec[3])
		client := strings.TrimSpace(rec[2])
		rub := util.ToFloat(rec[5])
		matched := false
		if no != "" {
			for _, d := range monthDeals[month] {
				if strings.TrimSpace(d.DealNumber) == no && d.DealDateISO == iso {
					if hasHash && !dry {
						if err := st.SetDealFirstTxHash(ctx, d.ID, hash); err != nil {
							return res, err
						}
					}
					closed, err := applyClose(ctx, st, d, dry, closeDeals)
					if err != nil {
						return res, err
					}
					if closed {
						res.Closed++
					}
					res.Deals++
					matched = true
					break
				}
			}
		}
		if !matched {
			for _, d := range monthDeals[month] {
				if d.DealDateISO == iso && containsNorm(d.ClientName+" "+d.ClientINN, client) && sameAmount(d.FiatAmount, rub) {
					if hasHash && !dry {
						if err := st.SetDealFirstTxHash(ctx, d.ID, hash); err != nil {
							return res, err
						}
					}
					closed, err := applyClose(ctx, st, d, dry, closeDeals)
					if err != nil {
						return res, err
					}
					if closed {
						res.Closed++
					}
					res.Deals++
					matched = true
					break
				}
			}
		}
		if !matched {
			// запасной вариант: на эту дату ровно одна сделка с такой суммой
			var cands []*storage.Deal
			for _, d := range monthDeals[month] {
				if d.DealDateISO == iso && sameAmount(d.FiatAmount, rub) && rub != 0 {
					cands = append(cands, d)
				}
			}
			if len(cands) == 1 {
				d := cands[0]
				if hasHash && !dry {
					if err := st.SetDealFirstTxHash(ctx, d.ID, hash); err != nil {
						return res, err
					}
				}
				closed, err := applyClose(ctx, st, d, dry, closeDeals)
				if err != nil {
					return res, err
				}
				if closed {
					res.Closed++
				}
				res.Deals++
				matched = true
			}
		}
		if !matched {
			for _, b := range monthBbs[month] {
				if b.BuyDateISO == iso && containsNorm(b.SupplierName, client) && sameAmount(b.RubAmount, rub) {
					if hasHash && !dry {
						if err := st.SetBuybackHash(ctx, b.ID, hash); err != nil {
							return res, err
						}
					}
					res.Buybacks++
					matched = true
					break
				}
			}
		}
		if !matched && hasHash {
			res.NotFound++
			if len(res.Unmatched) < 40 {
				res.Unmatched = append(res.Unmatched,
					fmt.Sprintf("%s · %s · %s ₽ · %s", iso, rec[1], rec[5], rec[2]))
			}
		}
	}
	return res, nil
}

// closeIfAwaitingAct — если у сделки проставлены оплата и USDT, но нет акта,
// закрывает её (дата акта = дата сделки). Возвращает true, если закрыли.
func closeIfAwaitingAct(ctx context.Context, st *storage.Store, d *storage.Deal) (bool, error) {
	if d.ActAt != "" || d.PaidAt == "" || d.USDTAt == "" || d.DealDateISO == "" {
		return false, nil
	}
	if err := st.SetDealActDate(ctx, d.ID, d.DealDateISO); err != nil {
		return false, err
	}
	return true, nil
}

// applyClose — закрывает сделку; в dry-режиме только считает, что изменилось бы.
func applyClose(ctx context.Context, st *storage.Store, d *storage.Deal, dry, full bool) (bool, error) {
	if dry {
		return wouldClose(d, full), nil
	}
	return closeDealStages(ctx, st, d, full)
}

// wouldClose — изменится ли сделка при закрытии.
func wouldClose(d *storage.Deal, full bool) bool {
	if d.DealDateISO == "" {
		return false
	}
	if full {
		return d.PaidAt == "" || d.USDTAt == "" || d.ActAt == ""
	}
	return d.ActAt == "" && d.PaidAt != "" && d.USDTAt != ""
}

// closeDealStages — проставляет недостающие этапы сделки: оплата получена,
// USDT отправлен, акт — датой сделки. Существующие значения и файлы не трогает.
// full=false — только закрыть «ждёт акта» (когда оплата и USDT уже отмечены).
func closeDealStages(ctx context.Context, st *storage.Store, d *storage.Deal, full bool) (bool, error) {
	if !full {
		return closeIfAwaitingAct(ctx, st, d)
	}
	if d.DealDateISO == "" {
		return false, nil
	}
	changed := false
	if d.PaidAt == "" {
		if err := st.SetDealPaid(ctx, d.ID, d.DealDateISO, d.FiatAmount, "по журналу сделок"); err != nil {
			return false, err
		}
		changed = true
	}
	if d.USDTAt == "" {
		if err := st.SetDealUSDT(ctx, d.ID, d.DealDateISO, ""); err != nil {
			return false, err
		}
		changed = true
	}
	if d.ActAt == "" {
		if err := st.SetDealActDate(ctx, d.ID, d.DealDateISO); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// CloseAwaitingAct — закрывает все сделки «ждёт акта» (оплата и USDT есть,
// акта нет). month пустой — все месяцы. dry — только посчитать.
func CloseAwaitingAct(ctx context.Context, st *storage.Store, month string, dry bool) (int, error) {
	deals, err := st.DealsAwaitingAct(ctx, month)
	if err != nil {
		return 0, err
	}
	if dry {
		return len(deals), nil
	}
	n, err := st.CloseDealsAwaitingAct(ctx, month)
	return int(n), err
}

// AwaitingActDeals — список сделок «ждёт акта» (для показа в боте/CLI).
func AwaitingActDeals(ctx context.Context, st *storage.Store, month string) ([]*storage.Deal, error) {
	return st.DealsAwaitingAct(ctx, month)
}

func readCSV(path string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = ';'
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 && len(rows[0]) > 0 {
		rows[0][0] = strings.TrimPrefix(rows[0][0], "\ufeff")
	}
	return rows[1:], nil // без заголовка
}

// normDate: 'YYYY-MM-DD' или 'ДД.ММ.ГГГГ' → (ISO, ДД.ММ.ГГГГ).
func normDate(s string) (string, string) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.Format("2006-01-02"), t.Format("02.01.2006")
	}
	if t, err := time.Parse("02.01.2006", s); err == nil {
		return t.Format("2006-01-02"), t.Format("02.01.2006")
	}
	return "", ""
}

// sameAmount — совпадение сумм с допуском (пустая сумма в CSV — любой).
func sameAmount(a, b float64) bool {
	if b == 0 {
		return true
	}
	d := a - b
	return d < 0.01 && d > -0.01
}

func containsNorm(hay, needle string) bool {
	h := normName(hay)
	n := normName(needle)
	if n == "" || h == "" {
		return false
	}
	// строка из CSV может быть длиннее (с ИНН) или короче названия в БД
	return strings.Contains(h, n) || strings.Contains(n, h)
}

func normName(s string) string {
	s = strings.ToLower(s)
	s = strings.NewReplacer("«", "", "»", "", "\"", "", "“", "", "”", "", " ", "", "-", "").Replace(s)
	return s
}

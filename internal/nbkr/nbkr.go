// Package nbkr — официальные курсы Национального банка КР.
//
// Источник: страница истории курсов nbkr.kg (index1.jsp?item=1562):
//   valuta_id=44 — 1 российский рубль (RUB за 1 сом),
//   valuta_id=15 — 1 доллар США (сомов за 1 USD).
//
// Курсы сохраняются в БД (таблица nbkr_rates) и дальше отчёт берёт их оттуда;
// недостающие дни догружаются с сайта автоматически.
package nbkr

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hodler-doc-bot/internal/storage"
)

const historyURL = "https://www.nbkr.kg/index1.jsp?item=1562&lang=RUS&valuta_id=%d" +
	"&beg_day=%s&beg_month=%s&beg_year=%s&end_day=%s&end_month=%s&end_year=%s"

var (
	trRe   = regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`)
	tdRe   = regexp.MustCompile(`(?s)<t[dh][^>]*>(.*?)</t[dh]>`)
	dateRe = regexp.MustCompile(`^(\d{2})\.(\d{2})\.(\d{4})$`)
	numRe  = regexp.MustCompile(`^(\d+),(\d+)$`)
)

// FetchRates — курсы за период (включительно) с сайта НБКР: строка 'YYYY-MM-DD' → значение.
// valuta_id: 44 — рублей за 1 сом, 15 — сомов за 1 USD.
func FetchRates(ctx context.Context, fromISO, toISO string, valutaID int) (map[string]float64, error) {
	from, err := time.Parse("2006-01-02", fromISO)
	if err != nil {
		return nil, fmt.Errorf("дата с %q: %w", fromISO, err)
	}
	to, err := time.Parse("2006-01-02", toISO)
	if err != nil {
		return nil, fmt.Errorf("дата по %q: %w", toISO, err)
	}
	url := fmt.Sprintf(historyURL, valutaID,
		from.Format("02"), from.Format("01"), from.Format("2006"),
		to.Format("02"), to.Format("01"), to.Format("2006"))
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (hodler-doc-bot)")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("запрос к НБКР: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("НБКР вернул код %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	return parseRates(string(body))
}

// parseRates разбирает HTML-таблицу истории курсов.
func parseRates(html string) (map[string]float64, error) {
	out := map[string]float64{}
	for _, tr := range trRe.FindAllStringSubmatch(html, -1) {
		var date, num string
		for _, raw := range tdRe.FindAllStringSubmatch(tr[1], -1) {
			cell := cleanText(raw[1])
			if date == "" {
				if m := dateRe.FindStringSubmatch(cell); m != nil {
					date = m[3] + "-" + m[2] + "-" + m[1]
					continue
				}
			}
			if num == "" {
				if m := numRe.FindStringSubmatch(cell); m != nil {
					num = m[1] + "." + m[2]
				}
			}
		}
		if date == "" || num == "" {
			continue
		}
		v, err := strconv.ParseFloat(num, 64)
		if err != nil || v <= 0 {
			continue
		}
		out[date] = v
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("в ответе НБКР не найдено ни одного курса")
	}
	return out, nil
}

// cleanText убирает теги, &nbsp; и лишние пробелы.
func cleanText(s string) string {
	s = strings.NewReplacer("<", " <", ">", "> ").Replace(s)
	s = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(s, " ")
	s = strings.NewReplacer("&nbsp;", " ", "&laquo;", "«", "&raquo;", "»", "&amp;", "&").Replace(s)
	return strings.TrimSpace(s)
}

// MonthDays — все дни месяца 'YYYY-MM' в ISO.
func MonthDays(month string) []string {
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

// Result — итог подтягивания курсов.
type Result struct {
	Rub, Usd   map[string]float64 // по датам месяца
	FetchedRub int                // сколько дней догружено с сайта
	FetchedUsd int
	Source     string // "база" | "база + сайт НБКР" | "сайт недоступен"
}

// EnsureMonthRates — курсы месяца в БД: берёт сохранённые, недостающие дни
// догружает с сайта НБКР и сохраняет. Ошибка сети не фатальна: если сайт
// недоступен, возвращаются уже сохранённые курсы (источник — «сайт недоступен»).
func EnsureMonthRates(ctx context.Context, st *storage.Store, month string) (Result, error) {
	res := Result{Source: "база"}
	days := MonthDays(month)
	if len(days) == 0 {
		return res, fmt.Errorf("месяц в формате YYYY-MM: %q", month)
	}
	from, to := days[0], days[len(days)-1]
	saved, err := st.RatesRange(ctx, from, to)
	if err != nil {
		return res, err
	}
	missingRub, missingUsd := 0, 0
	for _, d := range days {
		r, ok := saved[d]
		if !ok || r.Rub <= 0 {
			missingRub++
		}
		if !ok || r.Usd <= 0 {
			missingUsd++
		}
	}
	fetchErr := error(nil)
	if missingRub > 0 || missingUsd > 0 {
		rows := map[string]storage.RateRow{}
		for d, r := range saved {
			rows[d] = r
		}
		if missingRub > 0 {
			rub, err := FetchRates(ctx, from, to, 44)
			if err == nil {
				res.FetchedRub = len(rub)
				for d, v := range rub {
					r := rows[d]
					r.Date, r.Rub = d, v
					rows[d] = r
				}
			} else {
				fetchErr = err
			}
		}
		if missingUsd > 0 {
			usd, err := FetchRates(ctx, from, to, 15)
			if err == nil {
				res.FetchedUsd = len(usd)
				for d, v := range usd {
					r := rows[d]
					r.Date, r.Usd = d, v
					rows[d] = r
				}
			} else if fetchErr == nil {
				fetchErr = err
			}
		}
		if len(rows) > 0 {
			list := make([]storage.RateRow, 0, len(rows))
			for _, r := range rows {
				list = append(list, r)
			}
			if err := st.SaveRates(ctx, list); err != nil {
				return res, err
			}
		}
		if res.FetchedRub > 0 || res.FetchedUsd > 0 {
			res.Source = "база + сайт НБКР"
		}
	}
	if fetchErr != nil && (res.FetchedRub == 0 && res.FetchedUsd == 0) {
		res.Source = "сайт недоступен"
	}
	// итоговые карты — из БД (то, что сохранено)
	saved, err = st.RatesRange(ctx, from, to)
	if err != nil {
		return res, err
	}
	res.Rub, res.Usd = map[string]float64{}, map[string]float64{}
	for d, r := range saved {
		if r.Rub > 0 {
			res.Rub[d] = r.Rub
		}
		if r.Usd > 0 {
			res.Usd[d] = r.Usd
		}
	}
	return res, nil
}

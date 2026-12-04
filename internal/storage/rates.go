package storage

import "context"

// RateRow — официальный курс НБКР за дату:
// Rub — рублей за 1 сом, Usd — сомов за 1 USD.
type RateRow struct {
	Date string
	Rub  float64
	Usd  float64
}

// RatesRange — сохранённые курсы за период (по дате 'YYYY-MM-DD').
func (s *Store) RatesRange(ctx context.Context, fromISO, toISO string) (map[string]RateRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT date, rub, usd FROM nbkr_rates WHERE date>=? AND date<=? ORDER BY date", fromISO, toISO)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]RateRow{}
	for rows.Next() {
		var date Str
		var rub, usd Float
		if err := rows.Scan(&date, &rub, &usd); err != nil {
			return nil, err
		}
		out[string(date)] = RateRow{Date: string(date), Rub: float64(rub), Usd: float64(usd)}
	}
	return out, rows.Err()
}

// SaveRates — сохраняет/обновляет курсы. Нулевое значение не затирает
// уже сохранённое (ручные правки сохраняются).
func (s *Store) SaveRates(ctx context.Context, rows []RateRow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		if r.Date == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO nbkr_rates (date, rub, usd) VALUES (?,?,?)
			ON CONFLICT(date) DO UPDATE SET
				rub=CASE WHEN excluded.rub>0 THEN excluded.rub ELSE rub END,
				usd=CASE WHEN excluded.usd>0 THEN excluded.usd ELSE usd END`,
			r.Date, r.Rub, r.Usd); err != nil {
			return err
		}
	}
	return tx.Commit()
}

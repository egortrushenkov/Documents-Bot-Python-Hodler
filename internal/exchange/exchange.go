// Package exchange — данные биржи HodlerEx из админки (для отчёта ФН).
//
//	GET /api/v3/admin/conversions/?date_from=YYYY-MM-DD&date_to=YYYY-MM-DD
//	GET /api/v3/admin/users/?search=<email>
//
// Берутся только завершённые конвертации: RUB→crypto — клиент купил у нас
// (лист «Покупка»), crypto→RUB — клиент продал нам (лист «Продажа»).
// Физлица — «Нерезидент» (пользователи в основном РФ), юрлица задаются
// маппингом email → «Название ИНН …».
package exchange

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const baseURL = "https://api.hodlerexchange.io/api/v3/admin"

// Срок жизни токена короткий — используется один раз при формировании отчёта.

// Conversion — завершённая конвертация на бирже.
type Conversion struct {
	ID           int64
	FromCurrency string
	ToCurrency   string
	FromAmount   float64
	ToAmount     float64
	Rate         float64
	CreatedAt    time.Time
	UserID       string
	Username     string
}

// User — карточка клиента биржи (для Ф.И.О. и ID).
type User struct {
	ID       string
	UserID   string // публичный ID (HDA…)
	FullName string
	Username string
	KYC      bool
}

// Row — строка для листа «Покупка» (IsBuy) или «Продажа» отчёта ФН.
type Row struct {
	Date     time.Time
	Name     string
	Resident string
	VAType   string
	Rate     float64
	Rub      float64
	USDT     float64
}

// DefaultOrgMap — email → «Название ИНН …» для юрлиц биржи.
var DefaultOrgMap = map[string]string{
	"product@emcd.io": "Exchange Management LLC ИНН 400429461",
}

// ParseOrgMap разбирает настройку вида «email=Название ИНН 123;email2=…».
func ParseOrgMap(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		email := strings.ToLower(strings.TrimSpace(kv[0]))
		name := strings.TrimSpace(kv[1])
		if email != "" && name != "" {
			out[email] = name
		}
	}
	return out
}

type apiConversion struct {
	ID           int64  `json:"id"`
	FromCurrency string `json:"from_currency"`
	ToCurrency   string `json:"to_currency"`
	FromAmount   string `json:"from_amount"`
	ToAmount     string `json:"to_amount"`
	Rate         string `json:"rate"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
	User         struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
}

type apiConversions struct {
	Conversions []apiConversion `json:"conversions"`
	Pagination  struct {
		HasNext bool `json:"has_next"`
	} `json:"pagination"`
}

type apiUser struct {
	ID       string `json:"id"`
	UserID   string `json:"user_id"`
	FullName string `json:"full_name"`
	Username string `json:"username"`
	KYC      bool   `json:"kyc_status"`
}

// num разбирает «123.456000000000000000» (пустая строка / «0E-18» → 0).
func num(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func get(ctx context.Context, token, path string, q url.Values, out any) error {
	u := baseURL + "/" + path + "/"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("accept", "application/json")
	req.Header.Set("authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("user-agent", "hodler-doc-bot")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("запрос к бирже: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return fmt.Errorf("биржa отклонила токен (код %d) — обновите Bearer token", resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("биржa вернула код %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("разбор ответа биржи: %w", err)
	}
	return nil
}

// FetchMonth — завершённые конвертации за месяц 'YYYY-MM'.
func FetchMonth(ctx context.Context, token, month string) ([]Conversion, error) {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return nil, fmt.Errorf("месяц в формате YYYY-MM: %q", month)
	}
	from := t.Format("2006-01-02")
	to := t.AddDate(0, 1, 0).Format("2006-01-02")
	var out []Conversion
	for page := 1; page <= 50; page++ {
		var resp apiConversions
		q := url.Values{}
		q.Set("date_from", from)
		q.Set("date_to", to)
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", "100")
		if err := get(ctx, token, "conversions", q, &resp); err != nil {
			return nil, err
		}
		for _, c := range resp.Conversions {
			if c.Status != "completed" {
				continue
			}
			created, err := time.Parse("2006-01-02T15:04:05", c.CreatedAt[:19])
			if err != nil {
				continue
			}
			out = append(out, Conversion{
				ID: c.ID, FromCurrency: c.FromCurrency, ToCurrency: c.ToCurrency,
				FromAmount: num(c.FromAmount), ToAmount: num(c.ToAmount), Rate: num(c.Rate),
				CreatedAt: created, UserID: c.User.ID, Username: c.User.Username,
			})
		}
		if !resp.Pagination.HasNext {
			break
		}
	}
	return out, nil
}

// FetchUser — карточка клиента по email.
func FetchUser(ctx context.Context, token, email string) (User, error) {
	var resp struct {
		Users []apiUser `json:"users"`
	}
	q := url.Values{}
	q.Set("search", email)
	q.Set("page_size", "5")
	if err := get(ctx, token, "users", q, &resp); err != nil {
		return User{}, err
	}
	for _, u := range resp.Users {
		if strings.EqualFold(u.Username, email) {
			return User{ID: u.ID, UserID: u.UserID, FullName: u.FullName, Username: u.Username, KYC: u.KYC}, nil
		}
	}
	if len(resp.Users) > 0 {
		u := resp.Users[0]
		return User{ID: u.ID, UserID: u.UserID, FullName: u.FullName, Username: u.Username, KYC: u.KYC}, nil
	}
	return User{}, fmt.Errorf("клиент %s не найден", email)
}

// NameOf — «ФИО ID HDA…» для физлица или «Название ИНН …» для юрлица из orgMap.
func NameOf(u User, orgMap map[string]string) string {
	if name, ok := orgMap[strings.ToLower(u.Username)]; ok {
		return name
	}
	nm := strings.TrimSpace(u.FullName)
	if nm == "" || strings.Contains(strings.ToLower(nm), "не указано") {
		nm = u.Username
	}
	if u.UserID != "" {
		return nm + " ID " + u.UserID
	}
	return nm
}

// Rows — строки для отчёта: buy (лист «Покупка») и sell (лист «Продажа»), по дате.
func Rows(convs []Conversion, users map[string]User, orgMap map[string]string) (buy, sell []Row) {
	for _, c := range convs {
		u := users[c.UserID]
		if u.ID == "" {
			u = User{Username: c.Username, FullName: c.Username}
		}
		row := Row{Date: c.CreatedAt, Name: NameOf(u, orgMap), Resident: "Нерезидент",
			VAType: c.ToCurrency, Rate: c.Rate}
		if c.FromCurrency == "RUB" {
			row.VAType = c.ToCurrency
			row.Rub, row.USDT = c.FromAmount, c.ToAmount
			buy = append(buy, row)
		} else {
			row.VAType = c.FromCurrency
			row.Rub, row.USDT = c.ToAmount, c.FromAmount
			sell = append(sell, row)
		}
	}
	sort.SliceStable(buy, func(i, j int) bool { return buy[i].Date.Before(buy[j].Date) })
	sort.SliceStable(sell, func(i, j int) bool { return sell[i].Date.Before(sell[j].Date) })
	return buy, sell
}

// Build — загружает месяц и возвращает строки для отчёта.
func Build(ctx context.Context, token, month string, extraOrg map[string]string) (buy, sell []Row, err error) {
	convs, err := FetchMonth(ctx, token, month)
	if err != nil {
		return nil, nil, err
	}
	users := map[string]User{}
	seen := map[string]bool{}
	for _, c := range convs {
		if seen[c.Username] {
			continue
		}
		seen[c.Username] = true
		if u, err := FetchUser(ctx, token, c.Username); err == nil {
			users[u.ID] = u
		}
	}
	orgMap := map[string]string{}
	for k, v := range DefaultOrgMap {
		orgMap[k] = v
	}
	for k, v := range extraOrg {
		orgMap[k] = v
	}
	buy, sell = Rows(convs, users, orgMap)
	return buy, sell, nil
}

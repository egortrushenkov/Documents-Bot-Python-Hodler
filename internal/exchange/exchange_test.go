package exchange

import (
	"testing"
	"time"
)

func conv(fromCur, toCur string, from, to, rate float64, email string) Conversion {
	return Conversion{
		FromCurrency: fromCur, ToCurrency: toCur, FromAmount: from, ToAmount: to, Rate: rate,
		CreatedAt: time.Date(2026, 11, 13, 17, 11, 0, 0, time.UTC), Username: email, UserID: "u-" + email,
	}
}

func TestRowsClassification(t *testing.T) {
	users := map[string]User{
		"u-sq.beatss@gmail.com": {ID: "u-sq.beatss@gmail.com", UserID: "HD5KWXRBNWR3",
			FullName: "Ашихмин Данила Дмитриевич", Username: "sq.beatss@gmail.com", KYC: true},
		"u-product@emcd.io": {ID: "u-product@emcd.io", UserID: "HDS46IBJ0B08",
			FullName: "ФИО не указано", Username: "product@emcd.io"},
	}
	convs := []Conversion{
		conv("RUB", "USDT", 468.31, 5.502107, 85.113849, "sq.beatss@gmail.com"),
		conv("RUB", "USDT", 500000, 5899.061164, 84.759249, "product@emcd.io"),
		conv("USDT", "RUB", 7050, 566090.33, 80.2965, "pavel@volkov.net"),
	}
	buy, sell := Rows(convs, users, DefaultOrgMap)
	if len(buy) != 2 || len(sell) != 1 {
		t.Fatalf("buy=%d sell=%d", len(buy), len(sell))
	}
	if buy[0].Name != "Exchange Management LLC ИНН 400429461" && buy[1].Name != "Exchange Management LLC ИНН 400429461" {
		t.Fatalf("EMCD не распознан: %q / %q", buy[0].Name, buy[1].Name)
	}
	// физлицо: ФИО + ID
	found := false
	for _, r := range buy {
		if r.Name == "Ашихмин Данила Дмитриевич ID HD5KWXRBNWR3" {
			found = true
			if r.Resident != "Нерезидент" {
				t.Fatalf("резидентство: %q", r.Resident)
			}
			if r.Rub != 468.31 || r.USDT != 5.502107 || r.Rate != 85.113849 {
				t.Fatalf("суммы: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("физлицо не найдено")
	}
	// продажа: USDT→RUB
	if sell[0].VAType != "USDT" || sell[0].Rub != 566090.33 || sell[0].USDT != 7050 {
		t.Fatalf("продажа: %+v", sell[0])
	}
}

func TestNameOfFallback(t *testing.T) {
	u := User{Username: "unknown@mail.ru", FullName: "ФИО не указано", UserID: "HDA1"}
	if got := NameOf(u, nil); got != "unknown@mail.ru ID HDA1" {
		t.Fatalf("NameOf: %q", got)
	}
}

func TestParseOrgMap(t *testing.T) {
	m := ParseOrgMap("product@emcd.io=Exchange Management LLC ИНН 400429461; x@y.ru = ООО «Х» ИНН 1 ")
	if m["product@emcd.io"] != "Exchange Management LLC ИНН 400429461" {
		t.Fatalf("emcd: %v", m)
	}
	if m["x@y.ru"] != "ООО «Х» ИНН 1" {
		t.Fatalf("x@y: %v", m)
	}
}

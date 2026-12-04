package report

import (
	"sort"
	"strings"
	"time"

	"hodler-doc-bot/internal/util"
)

// txRow — универсальная строка листа «Продажа»/«Покупка».
type txRow struct {
	date     time.Time
	name     string
	resident string
	va       string
	rate     float64
	rub      float64
	usdt     float64
	wallet   string // кошелёк клиента/поставщика
}

// saleRows — откупки (поставщики) + доп. строки биржи, по дате.
func saleRows(o *FNOptions) []txRow {
	out := make([]txRow, 0, len(o.Buybacks)+len(o.ExtraSale))
	for _, b := range o.Buybacks {
		name, _, resident := o.supplierRow(b)
		va := "USDT"
		if strings.Contains(strings.ToUpper(b.Note), "USDC") {
			va = "USDC"
		}
		date, _ := time.Parse("2006-01-02", b.BuyDateISO)
		out = append(out, txRow{date: date, name: name, resident: resident, va: va,
			rate: b.Rate, rub: b.RubAmount, usdt: util.Round2(b.USDT()), wallet: b.SupplierWallet})
	}
	for _, r := range o.ExtraSale {
		out = append(out, txRow{date: r.Date, name: r.Name, resident: r.Resident, va: r.VAType,
			rate: r.Rate, rub: r.Rub, usdt: util.Round2(r.USDT), wallet: r.Wallet})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].date.Before(out[j].date) })
	return out
}

// buyRows — продажи клиентам (сделки) + доп. строки биржи, по дате.
func buyRows(o *FNOptions) []txRow {
	deals := o.sellDeals()
	out := make([]txRow, 0, len(deals)+len(o.ExtraBuy))
	for _, d := range deals {
		name, _, resident := o.counterparty(d)
		date, _ := time.Parse("2006-01-02", d.DealDateISO)
		out = append(out, txRow{date: date, name: name, resident: resident, va: d.VAType,
			rate: util.ToFloat(d.ExchangeRate), rub: d.FiatAmount, usdt: util.Round2(d.VAAmount), wallet: d.ClientWallet})
	}
	for _, r := range o.ExtraBuy {
		out = append(out, txRow{date: r.Date, name: r.Name, resident: r.Resident, va: r.VAType,
			rate: r.Rate, rub: r.Rub, usdt: util.Round2(r.USDT), wallet: r.Wallet})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].date.Before(out[j].date) })
	return out
}

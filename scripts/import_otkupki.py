# -*- coding: utf-8 -*-
"""
Импорт откупок (покупок ВА у поставщиков) в журнал сделок бота из CSV.

Зачем: в ноябре 2026 откупки не заводились в боте, поэтому в выгрузке ФН
лист «Покупка» был пуст. Этот скрипт заводит их как сделки типа 'buy'
(«Покупаем ВА у клиента»), после чего через бота можно сгенерировать
акты (DOCX + PDF): 🗂 Сделки → сделка → «🖨 Сгенерировать документы».

Запуск (на сервере, из папки проекта, в окружении бота):
    python scripts/import_otkupki.py хэши_сделок_ноябрь_2026.csv [--dry-run]

CSV-формат (разделитель ';'): колонки Дата;Тип;Контрагент;Заявка;USDT;RUB;Курс;Хэш (TxID);Источник хэша
Импортируются строки с Тип == 'Покупка у поставщика (откупка)'.
"""
import asyncio
import csv
import sys
from datetime import datetime

import database as db

# Реквизиты поставщиков (нерезиденты КР)
SUPPLIERS = {
    "БРАЙТУМ": {"inn": "9909725770", "wallet": "TX2xWExhK74UhmPk76ECZ6k5vdXSs6LGRC"},
    "Пиксель": {"inn": "590995582", "wallet": "TJVHA56bg1ASYTCwdnc23aEoVy95JzyQix"},
    "K2A": {
        "inn": "9909748449",
        "wallet": "TMfE2Vz4y3G8dfnQhcUNuTGijQYiiTDfsT",
        "full_name": "Кей Ту Эй Лимитед (K2A Limited)",
        "short_name": "K2A Limited",
        "kpp": "263587001",
        "address": "Hong Kong, Tsim Sha Tsui, No 3 Salisbury Road, Star House, Unit No 532B on 5/F",
        "bank_name": "АО «ТелеПорт Банк»",
        "bank_account": "40807810300010000347",
        "bank_bik": "044525273",
    },
}
OP_WALLET = "TA1JsfZEe64XprMsHspDYGvqBu8ouYhqkq"


def _iso(date_str: str) -> str:
    return datetime.strptime(date_str.strip(), "%Y-%m-%d").strftime("%Y-%m-%d")


def _dmy(date_str: str) -> str:
    d = datetime.strptime(date_str.strip(), "%Y-%m-%d")
    return d.strftime("%d.%m.%Y")


def _float(v):
    try:
        return float(str(v).replace(" ", "").replace(",", "."))
    except Exception:
        return 0.0


def supplier_fields(name: str):
    n = name.lower()
    if "брайтум" in n:
        return SUPPLIERS["БРАЙТУМ"]
    if "пиксель" in n:
        return SUPPLIERS["Пиксель"]
    if "k2a" in n:
        return SUPPLIERS["K2A"]
    return {"inn": "", "wallet": ""}


def is_usdc(row) -> bool:
    # USDC ERC-20: заявка 51 (Брайтум) и Киркель — 10.11.2026 по 1 000 000 ₽
    return (row["Дата"][:10] == "2026-11-10" and _float(row.get("RUB")) == 1000000.0)


async def main(path: str, dry_run: bool = False):
    await db.init_db()

    existing = await db.get_recent_deals(limit=10000)
    seen = {(d["act_type"], d["deal_date_iso"], d["client_name"], d["fiat_amount"])
            for d in existing}

    rows = []
    with open(path, encoding="utf-8-sig") as f:
        reader = csv.DictReader(f, delimiter=";")
        for r in reader:
            if r.get("Тип", "").startswith("Покупка у поставщика"):
                rows.append(r)

    added, skipped = 0, 0
    for r in rows:
        date_iso = _iso(r["Дата"])
        client = (r["Контрагент"] or "").strip()
        rub = _float(r.get("RUB"))
        usdt = _float(r.get("USDT"))
        kurs = str(r.get("Курс") or "")
        tx_hash = (r.get("Хэш (TxID)") or "").strip() or "-"

        key = ("buy", date_iso, client, rub)
        if key in seen:
            skipped += 1
            continue
        seen.add(key)

        sup = supplier_fields(client)
        va = "USDC" if is_usdc(r) else "USDT"
        network = "ERC-20" if va == "USDC" else "TRC-20"

        # привязка к компании в базе (по ИНН или названию), если есть
        company_id = None
        if sup["inn"]:
            for c in await db.get_all_companies():
                if sup["inn"] and sup["inn"] in (c.get("inn") or ""):
                    company_id = c["id"]
                    break
        if company_id is None:
            for c in await db.get_all_companies():
                if client[:12].lower() in (c.get("short_name") or "").lower():
                    company_id = c["id"]
                    break
        # если компании нет — создаём с реквизитами из SUPPLIERS
        if company_id is None and sup.get("full_name"):
            company_id = await db.add_company({
                "full_name": sup["full_name"],
                "short_name": sup.get("short_name") or sup["full_name"],
                "inn": sup["inn"], "kpp": sup.get("kpp", ""),
                "reg_number": "", "address": sup.get("address", ""),
                "kio": "-", "inn_rf": "-", "kpp_rf": "-",
                "bank_name": sup.get("bank_name", ""),
                "bank_account": sup.get("bank_account", ""),
                "bank_bik": sup.get("bank_bik", ""),
                "wallet": sup["wallet"], "resident": "Нерезидент",
            })
            print(f"  создана компания: {sup['short_name']} (id {company_id})")

        deal = {
            "act_type": "buy",
            "deal_number": (r.get("Заявка") or "").strip(),
            "deal_date": _dmy(r["Дата"]),
            "deal_date_iso": date_iso,
            "execution_date": _dmy(r["Дата"]),
            "company_id": company_id,
            "client_name": client,
            "client_inn": sup["inn"],
            "client_resident": "Нерезидент",
            "va_type": va,
            "network": network,
            "va_amount": usdt,
            "fiat_amount": rub,
            "fiat_currency": "RUB",
            "exchange_rate": kurs.replace(".", ","),
            "kvvo": "",
            "tx_hash": tx_hash,
            "client_wallet": sup["wallet"] or "",
            "operator_wallet": OP_WALLET,
            "commission_fiat": "0%",
            "commission_va": "0%",
            "transactions": '[{"va_amount": "%s", "tx_hash": "%s"}]' % (usdt, tx_hash),
        }
        if dry_run:
            print("DRY:", deal["deal_date"], client, rub, "RUB", va, tx_hash[:12],
                  "| компания:", company_id)
        else:
            await db.add_deal(deal)
        added += 1

    print(f"Готово: добавлено {added}, пропущено (дубли) {skipped}."
          + (" (dry-run — в БД ничего не записано)" if dry_run else ""))


if __name__ == "__main__":
    if len(sys.argv) < 2:
        print(__doc__)
        sys.exit(1)
    csv_path = sys.argv[1]
    dry = "--dry-run" in sys.argv
    asyncio.run(main(csv_path, dry))

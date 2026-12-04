# -*- coding: utf-8 -*-
"""
Проставление хэшей транзакций в существующие сделки журнала из CSV.

Запуск (на сервере, из папки проекта, в окружении бота):
    python scripts/import_hashes.py хэши_сделок_ноябрь_2026.csv [--dry-run]

Сопоставление:
  1) по номеру заявки + дате (для продаж);
  2) по клиенту + сумме RUB + дате (для откупок и строк без номера).
CSV-формат: Дата;Тип;Контрагент;Заявка;USDT;RUB;Курс;Хэш (TxID);Источник хэша
"""
import asyncio
import csv
import sys

import database as db


def _float(v):
    try:
        return float(str(v).replace(" ", "").replace(",", "."))
    except Exception:
        return 0.0


async def main(path: str, dry_run: bool = False):
    await db.init_db()
    deals = await db.get_recent_deals(limit=100000)

    rows = []
    with open(path, encoding="utf-8-sig") as f:
        for r in csv.DictReader(f, delimiter=";"):
            h = (r.get("Хэш (TxID)") or "").strip()
            if h and len(h) >= 40:
                rows.append(r)

    matched, unmatched = [], []
    for r in rows:
        no = (r.get("Заявка") or "").strip()
        date_iso = r["Дата"][:10]
        client = (r.get("Контрагент") or "").strip()
        rub = _float(r.get("RUB"))
        h = r["Хэш (TxID)"].strip()

        deal = None
        if no:
            for d in deals:
                if (str(d.get("deal_number") or "").strip() == no
                        and (d.get("deal_date_iso") or "") == date_iso):
                    deal = d
                    break
        if deal is None:
            for d in deals:
                if ((d.get("deal_date_iso") or "") == date_iso
                        and client.lower() in (d.get("client_name") or "").lower()
                        and abs((d.get("fiat_amount") or 0) - rub) < 0.01):
                    deal = d
                    break
        if deal is None:
            unmatched.append(r)
            continue
        if dry_run:
            print("DRY: set hash", h[:14], "→", deal["id"], deal["deal_number"], deal["client_name"])
        else:
            await db.set_deal_hash(deal["id"], h)
        matched.append((deal["id"], h))

    print(f"Хэшей проставлено: {len(matched)}, не найдены сделки: {len(unmatched)}"
          + (" (dry-run)" if dry_run else ""))
    for r in unmatched:
        print("  нет сделки:", r["Дата"], r["Тип"][:20], r["Контрагент"][:30], r.get("RUB"))


if __name__ == "__main__":
    if len(sys.argv) < 2:
        print(__doc__)
        sys.exit(1)
    csv_path = sys.argv[1]
    dry = "--dry-run" in sys.argv
    asyncio.run(main(csv_path, dry))

# -*- coding: utf-8 -*-
"""
Пакетная генерация актов (DOCX + PDF) по сделкам журнала на сервере.

Запуск (на сервере, из папки проекта, в окружении бота, с LibreOffice):
    python scripts/generate_acts.py --month 2026-11                # все сделки месяца
    python scripts/generate_acts.py --type buy                     # только откупки
    python scripts/generate_acts.py --ids 12,15,20                 # конкретные сделки
    python scripts/generate_acts.py --month 2026-11 --no-pdf       # только DOCX

Файлы складываются в data/output/acts_batch_<timestamp>/.
PDF конвертируется через LibreOffice (как в боте).
"""
import asyncio
import argparse
import json
import os
import sys
from datetime import datetime

import database as db
from services.doc_generator import generate_docx
from services.pdf_converter import convert_to_pdf
from config import OUTPUT_DIR


def _iso(s: str) -> str:
    return datetime.strptime(s.strip(), "%d.%m.%Y").strftime("%Y-%m-%d")


async def main():
    ap = argparse.ArgumentParser(description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--month", help="месяц YYYY-MM")
    ap.add_argument("--type", choices=["sell", "buy", "invoice"], help="тип сделки")
    ap.add_argument("--ids", help="ID сделок через запятую")
    ap.add_argument("--no-pdf", action="store_true", help="не конвертировать в PDF")
    ap.add_argument("--limit", type=int, default=500)
    args = ap.parse_args()

    await db.init_db()
    deals = await db.get_recent_deals(limit=args.limit)
    if args.month:
        deals = [d for d in deals if (d.get("deal_date_iso") or "").startswith(args.month)]
    if args.type:
        deals = [d for d in deals if d.get("act_type") == args.type]
    if args.ids:
        ids = {int(x) for x in args.ids.split(",") if x.strip()}
        deals = [d for d in deals if d.get("id") in ids]
    # снизу вверх: новые последними
    deals = list(reversed(deals))

    if not deals:
        print("Сделок по фильтру нет.")
        return

    out_dir = os.path.join(OUTPUT_DIR, f"acts_batch_{datetime.now():%Y%m%d_%H%M%S}")
    os.makedirs(out_dir, exist_ok=True)
    print(f"Сделок: {len(deals)} → {out_dir}")

    op = await db.get_all_settings()
    ok, skipped, failed = 0, 0, 0
    for i, d in enumerate(deals, 1):
        company_id = d.get("company_id")
        client = await db.get_company(company_id) if company_id else None
        if not client:
            print(f"[{i}/{len(deals)}] ПРОПУСК id={d['id']}: нет компании "
                  f"({d.get('client_name')})")
            skipped += 1
            continue
        custom = await db.get_company_custom(company_id) if company_id else {}
        try:
            deal_data = dict(d)
            try:
                deal_data["transactions"] = json.loads(deal_data.get("transactions") or "[]")
            except (TypeError, ValueError):
                deal_data["transactions"] = []
            if not deal_data.get("tx_hash") and deal_data["transactions"]:
                deal_data["tx_hash"] = deal_data["transactions"][0].get("tx_hash", "")

            docx_path = await asyncio.to_thread(generate_docx, deal_data, op, client, custom)
            base = os.path.basename(docx_path)
            final_docx = os.path.join(out_dir, base)
            os.replace(docx_path, final_docx)

            pdf_note = ""
            if not args.no_pdf:
                pdf_path = await convert_to_pdf(final_docx)
                if pdf_path and os.path.exists(pdf_path):
                    final_pdf = os.path.join(out_dir, os.path.basename(pdf_path))
                    os.replace(pdf_path, final_pdf)
                    pdf_note = f" + PDF ({os.path.basename(final_pdf)})"
                else:
                    pdf_note = " (PDF: не создан)"
            print(f"[{i}/{len(deals)}] OK id={d['id']} №{d.get('deal_number')} "
                  f"{d.get('client_name')}: {base}{pdf_note}")
            ok += 1
        except Exception as e:
            print(f"[{i}/{len(deals)}] ОШИБКА id={d['id']}: {e}")
            failed += 1

    print(f"\nГотово: {ok} актов, пропущено {skipped}, ошибок {failed}.")
    print(f"Папка: {out_dir}")


if __name__ == "__main__":
    asyncio.run(main())

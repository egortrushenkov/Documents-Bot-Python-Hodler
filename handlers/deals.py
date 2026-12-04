"""
Журнал сделок: просмотр, повторная отправка документов (по file_id из
Telegram — на диске ничего не хранится), приём подписанных актов и
выгрузка их ZIP-архивом по клиенту.
"""
import asyncio
import json
import os
import uuid
import zipfile
from datetime import datetime

from aiogram import Router, F
from aiogram.types import Message, CallbackQuery, FSInputFile
from aiogram.fsm.context import FSMContext

import database as db
from config import OUTPUT_DIR
from states import SignedForm, DealQueryForm, DealHashForm
from keyboards import (
    deals_menu_kb, deals_list_kb, deal_card_kb, confirm_deal_delete_kb,
    company_pick_kb, signed_done_kb, back_to_main_kb, skip_kb
)
from services.cleanup import try_remove
from services.doc_generator import generate_docx
from services.pdf_converter import convert_to_pdf
from utils import esc, safe_name_part

router = Router()

ACT_LABELS = {
    "sell":    "📤 Продажа ВА клиенту",
    "buy":     "📥 Покупка ВА у клиента",
    "invoice": "🧾 Счёт-заявка",
}


def _tx_hash_lines(d: dict) -> list:
    """Строки с хэшами транзакций для карточки сделки."""
    lines = []
    txs = json.loads(d.get("transactions") or "[]")
    top = d.get("tx_hash", "")
    if len(txs) > 1:
        for i, t in enumerate(txs, 1):
            h = t.get("tx_hash", "") or "-"
            lines.append(f"  {i}) <code>{esc(str(h))}</code>")
    else:
        h = top or (txs[0].get("tx_hash", "") if txs else "") or "-"
        lines.append(f"<b>Хэш:</b> <code>{esc(str(h))}</code>")
    return lines


def deal_card_text(d: dict, signed_count: int) -> str:
    txs = json.loads(d.get("transactions") or "[]")
    lines = [
        f"<b>{ACT_LABELS.get(d['act_type'], d['act_type'])} №{esc(d.get('deal_number','—'))}</b>",
        f"<b>Дата:</b> {esc(d.get('deal_date','—'))}   <b>Исполнение:</b> {esc(d.get('execution_date','—'))}",
        f"<b>Клиент:</b> {esc(d.get('client_name','—'))} ({esc(d.get('client_resident',''))})",
        "",
        f"<b>Актив:</b> {esc(d.get('va_type','—'))} ({esc(d.get('network','—'))})",
        f"<b>Сумма ВА:</b> {esc(d.get('va_amount','—'))}",
        f"<b>Сумма {esc(d.get('fiat_currency','RUB'))}:</b> {esc(d.get('fiat_amount','—'))}",
        f"<b>Курс:</b> {esc(d.get('exchange_rate','—'))}   <b>КВВО:</b> {esc(d.get('kvvo','—'))}",
    ]
    if len(txs) > 1:
        lines.append(f"<b>Транзакций:</b> {len(txs)}")
    lines.extend(_tx_hash_lines(d))
    lines.append("")
    lines.append(f"<b>Подписанных документов:</b> {signed_count}")
    return "\n".join(lines)


# ─── Меню журнала ─────────────────────────────────────────────────────────────

async def _show_deals_menu(answer_fn):
    await answer_fn(
        "🗂 <b>Журнал сделок</b>\n\nВсе сгенерированные акты сохраняются здесь. "
        "Документы хранятся в Telegram и доступны в любой момент.",
        reply_markup=deals_menu_kb(),
        parse_mode="HTML"
    )


@router.callback_query(F.data == "deals:menu")
async def deals_menu(cb: CallbackQuery, state: FSMContext):
    await state.clear()
    await _show_deals_menu(cb.message.edit_text)
    await cb.answer()


@router.message(F.text == "🗂 Сделки")
async def deals_menu_text(msg: Message, state: FSMContext):
    await state.clear()
    await _show_deals_menu(msg.answer)


@router.callback_query(F.data == "deals:recent")
async def deals_recent(cb: CallbackQuery):
    deals = await db.get_recent_deals(limit=10)
    if not deals:
        await cb.answer("Журнал пока пуст", show_alert=True)
        return
    await cb.message.edit_text(
        "🕐 <b>Последние сделки:</b>",
        reply_markup=deals_list_kb(deals),
        parse_mode="HTML"
    )
    await cb.answer()


# ─── Сделки за период ─────────────────────────────────────────────────────────

def _valid_iso_date(val: str) -> bool:
    try:
        datetime.strptime(val.strip(), "%d.%m.%Y")
        return True
    except ValueError:
        return False


def _iso(val: str) -> str:
    return datetime.strptime(val.strip(), "%d.%m.%Y").strftime("%Y-%m-%d")


@router.callback_query(F.data == "deals:period")
async def deals_period_start(cb: CallbackQuery, state: FSMContext):
    await state.clear()
    await state.set_state(DealQueryForm.start_date)
    await cb.message.edit_text(
        "📅 <b>Сделки за период</b>\n\n"
        "Введите <b>начальную дату</b> (ДД.ММ.ГГГГ):",
        parse_mode="HTML"
    )
    await cb.answer()


@router.message(DealQueryForm.start_date)
async def deals_period_input_start(msg: Message, state: FSMContext):
    val = msg.text.strip()
    if not _valid_iso_date(val):
        await msg.answer("❌ Формат: ДД.ММ.ГГГГ — например, 01.11.2026")
        return
    await state.update_data(q_start=val)
    await state.set_state(DealQueryForm.end_date)
    await msg.answer("Введите <b>конечную дату</b> (ДД.ММ.ГГГГ):", parse_mode="HTML")


@router.message(DealQueryForm.end_date)
async def deals_period_input_end(msg: Message, state: FSMContext):
    val = msg.text.strip()
    if not _valid_iso_date(val):
        await msg.answer("❌ Формат: ДД.ММ.ГГГГ — например, 30.11.2026")
        return
    data = await state.get_data()
    start, end = _iso(data["q_start"]), _iso(val)
    if start > end:
        await msg.answer("❌ Начальная дата позже конечной.")
        return
    await state.clear()
    deals = await db.get_deals_by_period(start, end)
    if not deals:
        await msg.answer(
            f"За период {data['q_start']} – {val} сделок нет.",
            reply_markup=back_to_main_kb()
        )
        return
    await msg.answer(
        f"📅 <b>Сделки за {data['q_start']} – {val}</b> ({len(deals)}):",
        reply_markup=deals_list_kb(deals),
        parse_mode="HTML"
    )


# ─── Сделки без хэшей ─────────────────────────────────────────────────────────

@router.callback_query(F.data == "deals:nohash")
async def deals_no_hash(cb: CallbackQuery):
    deals = await db.get_deals_without_hash(limit=100)
    if not deals:
        await cb.answer("Сделок без хэшей нет 🎉", show_alert=True)
        return
    await cb.message.edit_text(
        f"🧾 <b>Сделки без хэша</b> ({len(deals)}):\n"
        "Откройте сделку и нажмите «✏️ Добавить хэш»:",
        reply_markup=deals_list_kb(deals),
        parse_mode="HTML"
    )
    await cb.answer()


# ─── Добавление хэша в существующую сделку ───────────────────────────────────

@router.callback_query(F.data.startswith("deal_hash:"))
async def deal_hash_ask(cb: CallbackQuery, state: FSMContext):
    deal_id = int(cb.data.split(":")[1])
    d = await db.get_deal(deal_id)
    if not d:
        await cb.answer("Сделка не найдена", show_alert=True)
        return
    await state.set_state(DealHashForm.waiting_hash)
    await state.update_data(hash_deal_id=deal_id)
    txs = json.loads(d.get("transactions") or "[]")
    current = d.get("tx_hash") or (txs[0].get("tx_hash", "") if txs else "")
    await cb.message.answer(
        f"✏️ <b>Хэш сделки №{esc(d.get('deal_number'))}</b>\n"
        f"Текущий: <code>{esc(str(current or '-'))}</code>\n\n"
        "Введите новый tx hash (или <code>-</code>, чтобы очистить):",
        reply_markup=skip_kb("hash:skip", "Отмена"),
        parse_mode="HTML"
    )
    await cb.answer()


@router.callback_query(DealHashForm.waiting_hash, F.data == "hash:skip")
async def deal_hash_cancel(cb: CallbackQuery, state: FSMContext):
    await state.clear()
    await cb.answer("Отменено", show_alert=True)


@router.message(DealHashForm.waiting_hash)
async def deal_hash_input(msg: Message, state: FSMContext):
    data = await state.get_data()
    deal_id = data.get("hash_deal_id")
    await state.clear()
    if not deal_id:
        return
    await db.set_deal_hash(deal_id, msg.text.strip())
    await msg.answer("✅ Хэш сохранён.")
    d = await db.get_deal(deal_id)
    signed = await db.count_signed_docs(deal_id)
    has_files = bool(d.get("docx_file_id") or d.get("pdf_file_id"))
    await msg.answer(
        deal_card_text(d, signed),
        reply_markup=deal_card_kb(deal_id, has_files, signed),
        parse_mode="HTML"
    )


# ─── Повторная генерация документов (DOCX + PDF) по сделке ────────────────────

@router.callback_query(F.data.startswith("deal_gen:"))
async def deal_generate_docs(cb: CallbackQuery):
    deal_id = int(cb.data.split(":")[1])
    d = await db.get_deal(deal_id)
    if not d:
        await cb.answer("Сделка не найдена", show_alert=True)
        return
    client = await db.get_company(d.get("company_id")) if d.get("company_id") else None
    if not client:
        await cb.answer("У сделки нет клиента в базе — документы сгенерировать нельзя",
                        show_alert=True)
        return
    op = await db.get_all_settings()
    custom = await db.get_company_custom(d["company_id"]) if d.get("company_id") else {}

    await cb.answer("⏳ Генерирую документы...")
    status = await cb.message.answer("⏳ Создаю DOCX...")
    try:
        deal_data = dict(d)
        # в БД transactions хранится JSON-строкой — для генератора нужен список
        try:
            deal_data["transactions"] = json.loads(deal_data.get("transactions") or "[]")
        except (TypeError, ValueError):
            deal_data["transactions"] = []
        # если хэш остался только в транзакции — поднимаем его в поле сделки
        if not deal_data.get("tx_hash") and deal_data["transactions"]:
            deal_data["tx_hash"] = deal_data["transactions"][0].get("tx_hash", "")
        docx_path = await asyncio.to_thread(generate_docx, deal_data, op, client, custom)
        await status.edit_text("⏳ Конвертирую в PDF...")
        pdf_path = None
        try:
            pdf_path = await convert_to_pdf(docx_path)
        except Exception as e:
            pdf_err = str(e)
        else:
            pdf_err = ""

        caption = (
            f"✅ <b>Документы по сделке №{esc(d.get('deal_number'))}</b>\n"
            f"{ACT_LABELS.get(d.get('act_type'), '')} · {esc(d.get('client_name',''))}"
        )
        md = await cb.message.answer_document(
            FSInputFile(docx_path, filename=os.path.basename(docx_path)),
            caption=caption + "\n📄 DOCX",
            parse_mode="HTML"
        )
        docx_file_id = md.document.file_id if md.document else ""
        pdf_file_id, pdf_name = "", ""
        if pdf_path:
            m = await cb.message.answer_document(
                FSInputFile(pdf_path, filename=os.path.basename(pdf_path)),
                caption=caption + "\n📑 PDF",
                parse_mode="HTML"
            )
            pdf_file_id = m.document.file_id if m.document else ""
            pdf_name = os.path.basename(pdf_path)
        elif pdf_err:
            await cb.message.answer(f"⚠️ PDF не создан:\n<code>{esc(pdf_err)}</code>",
                                    parse_mode="HTML")

        # обновляем file_id в журнале, чтобы документы можно было переслать потом
        await db.update_deal_docs(deal_id, docx_file_id=docx_file_id,
                                  pdf_file_id=pdf_file_id,
                                  docx_name=os.path.basename(docx_path),
                                  pdf_name=pdf_name)
        try_remove(docx_path, pdf_path)
        await status.delete()
    except Exception as e:
        await status.edit_text(f"❌ <b>Ошибка генерации</b>\n<code>{esc(str(e))}</code>",
                               parse_mode="HTML")


@router.callback_query(F.data == "deals:by_company")
async def deals_by_company(cb: CallbackQuery):
    companies = await db.get_all_companies()
    if not companies:
        await cb.answer("Нет компаний", show_alert=True)
        return
    await cb.message.edit_text(
        "Выберите клиента:",
        reply_markup=company_pick_kb(companies, "deals_c")
    )
    await cb.answer()


@router.callback_query(F.data.startswith("deals_c:"))
async def deals_of_company(cb: CallbackQuery):
    cid = int(cb.data.split(":")[1])
    deals = await db.get_recent_deals(limit=10, company_id=cid)
    if not deals:
        await cb.answer("По этому клиенту сделок нет", show_alert=True)
        return
    await cb.message.edit_text(
        f"🏢 <b>Сделки клиента {deals[0].get('client_name','')}:</b>",
        reply_markup=deals_list_kb(deals),
        parse_mode="HTML"
    )
    await cb.answer()


# ─── Карточка сделки ──────────────────────────────────────────────────────────

@router.callback_query(F.data.startswith("deal:"))
async def deal_card(cb: CallbackQuery, state: FSMContext):
    await state.clear()
    deal_id = int(cb.data.split(":")[1])
    d = await db.get_deal(deal_id)
    if not d:
        await cb.answer("Сделка не найдена", show_alert=True)
        return
    signed = await db.count_signed_docs(deal_id)
    has_files = bool(d.get("docx_file_id") or d.get("pdf_file_id"))
    await cb.message.edit_text(
        deal_card_text(d, signed),
        reply_markup=deal_card_kb(deal_id, has_files, signed),
        parse_mode="HTML"
    )
    await cb.answer()


@router.callback_query(F.data.startswith("deal_docs:"))
async def deal_send_docs(cb: CallbackQuery):
    deal_id = int(cb.data.split(":")[1])
    d = await db.get_deal(deal_id)
    if not d:
        await cb.answer("Сделка не найдена", show_alert=True)
        return
    sent = False
    for fid, name in ((d.get("docx_file_id"), d.get("docx_name")),
                      (d.get("pdf_file_id"), d.get("pdf_name"))):
        if fid:
            try:
                await cb.message.answer_document(fid, caption=name or None)
                sent = True
            except Exception:
                pass
    await cb.answer("📄 Отправлено" if sent else "Файлы недоступны", show_alert=not sent)


@router.callback_query(F.data.startswith("deal_signed:"))
async def deal_send_signed(cb: CallbackQuery):
    deal_id = int(cb.data.split(":")[1])
    docs = await db.get_signed_docs(deal_id=deal_id)
    if not docs:
        await cb.answer("Подписанных документов нет", show_alert=True)
        return
    for doc in docs:
        try:
            await cb.message.answer_document(doc["file_id"], caption=doc.get("file_name") or None)
        except Exception:
            try:
                # file_id фото нельзя отправить как документ
                await cb.message.answer_photo(doc["file_id"], caption=doc.get("file_name") or None)
            except Exception:
                await cb.message.answer(f"⚠️ Не удалось отправить {esc(doc.get('file_name','файл'))}")
    await cb.answer("📥 Отправлено")


# ─── Удаление из журнала ──────────────────────────────────────────────────────

@router.callback_query(F.data.startswith("deal_del:"))
async def deal_delete_ask(cb: CallbackQuery):
    deal_id = int(cb.data.split(":")[1])
    await cb.message.edit_text(
        "⚠️ Удалить сделку из журнала?\n"
        "Записи о подписанных документах этой сделки тоже удалятся "
        "(сами файлы в чатах Telegram останутся).",
        reply_markup=confirm_deal_delete_kb(deal_id)
    )
    await cb.answer()


@router.callback_query(F.data.startswith("deal_del_yes:"))
async def deal_delete(cb: CallbackQuery):
    deal_id = int(cb.data.split(":")[1])
    await db.delete_deal(deal_id)
    await cb.answer("🗑 Удалено", show_alert=True)
    await _show_deals_menu(cb.message.edit_text)


# ─── Приём подписанных актов ──────────────────────────────────────────────────

@router.callback_query(F.data.startswith("deal_attach:"))
async def attach_start(cb: CallbackQuery, state: FSMContext):
    deal_id = int(cb.data.split(":")[1])
    d = await db.get_deal(deal_id)
    if not d:
        await cb.answer("Сделка не найдена", show_alert=True)
        return
    await state.set_state(SignedForm.waiting_files)
    await state.update_data(attach_deal_id=deal_id,
                            attach_company_id=d.get("company_id"),
                            attach_count=0)
    await cb.message.answer(
        f"📎 <b>Подписанные документы к сделке №{d.get('deal_number')}</b>\n\n"
        f"Пришлите файлы (PDF, DOCX, скан) — можно несколько подряд.\n"
        f"Когда закончите, нажмите «Готово».",
        reply_markup=signed_done_kb(),
        parse_mode="HTML"
    )
    await cb.answer()


@router.message(SignedForm.waiting_files, F.document)
async def attach_document(msg: Message, state: FSMContext):
    data = await state.get_data()
    await db.add_signed_doc(
        data.get("attach_company_id"), data.get("attach_deal_id"),
        msg.document.file_id, msg.document.file_name or "document"
    )
    count = data.get("attach_count", 0) + 1
    await state.update_data(attach_count=count)
    await msg.answer(f"✅ Сохранено ({count} шт.). Ещё файл или «Готово».",
                     reply_markup=signed_done_kb())


@router.message(SignedForm.waiting_files, F.photo)
async def attach_photo(msg: Message, state: FSMContext):
    data = await state.get_data()
    deal_id = data.get("attach_deal_id")
    await db.add_signed_doc(
        data.get("attach_company_id"), deal_id,
        msg.photo[-1].file_id, f"scan_deal_{deal_id}.jpg"
    )
    count = data.get("attach_count", 0) + 1
    await state.update_data(attach_count=count)
    await msg.answer(f"✅ Скан сохранён ({count} шт.). Ещё файл или «Готово».",
                     reply_markup=signed_done_kb())


@router.message(SignedForm.waiting_files)
async def attach_other(msg: Message):
    await msg.answer("Пришлите файл документом или фото, либо нажмите «Готово».",
                     reply_markup=signed_done_kb())


@router.callback_query(SignedForm.waiting_files, F.data == "signed:done")
async def attach_done(cb: CallbackQuery, state: FSMContext):
    data = await state.get_data()
    count = data.get("attach_count", 0)
    await state.clear()
    await cb.message.edit_text(
        f"📎 Готово: прикреплено документов — {count}.",
        reply_markup=back_to_main_kb()
    )
    await cb.answer()


# ─── Архив подписанных по клиенту (ZIP) ───────────────────────────────────────

@router.callback_query(F.data == "arch:menu")
async def archive_menu(cb: CallbackQuery):
    companies = await db.get_all_companies()
    if not companies:
        await cb.answer("Нет компаний", show_alert=True)
        return
    await cb.message.edit_text(
        "📦 <b>Архив подписанных документов</b>\n\nВыберите клиента — "
        "бот соберёт все его подписанные документы в ZIP:",
        reply_markup=company_pick_kb(companies, "arch"),
        parse_mode="HTML"
    )
    await cb.answer()


def _zip_files(zip_path: str, files: list[tuple[str, str]]):
    """files: [(tmp_path, arcname)]. Синхронно — вызывается через to_thread."""
    with zipfile.ZipFile(zip_path, "w", zipfile.ZIP_DEFLATED) as zf:
        for tmp, name in files:
            zf.write(tmp, arcname=name)


@router.callback_query(F.data.startswith("arch:") & (F.data != "arch:menu"))
async def archive_build(cb: CallbackQuery):
    cid = int(cb.data.split(":")[1])
    company = await db.get_company(cid)
    if not company:
        await cb.answer("Компания не найдена", show_alert=True)
        return
    docs = await db.get_signed_docs(company_id=cid)
    if not docs:
        await cb.answer("У клиента нет подписанных документов", show_alert=True)
        return

    await cb.answer("⏳ Собираю архив...")
    status = await cb.message.answer(f"⏳ Скачиваю {len(docs)} файлов из Telegram...")

    short = safe_name_part(company.get("short_name", ""))
    os.makedirs(OUTPUT_DIR, exist_ok=True)
    # uuid в путях: два одновременных запроса не затирают файлы друг друга
    run_id = uuid.uuid4().hex[:8]
    zip_path = os.path.join(OUTPUT_DIR, f"signed_{cid}_{run_id}.zip")

    downloaded: list[tuple[str, str]] = []   # (tmp_path, имя внутри архива)
    failed = 0
    try:
        used_names = set()
        for i, doc in enumerate(docs, 1):
            tmp = os.path.join(OUTPUT_DIR, f"tmp_signed_{run_id}_{i}")
            try:
                await cb.bot.download(doc["file_id"], destination=tmp)
            except Exception:
                failed += 1
                try_remove(tmp)
                continue
            name = doc.get("file_name") or f"document_{i}"
            base, ext = os.path.splitext(name)
            while name in used_names:
                name = f"{base}_{i}{ext}"
            used_names.add(name)
            downloaded.append((tmp, name))

        if downloaded:
            await asyncio.to_thread(_zip_files, zip_path, downloaded)
            note = f"\n⚠️ Не удалось скачать: {failed}" if failed else ""
            await cb.message.answer_document(
                FSInputFile(zip_path, filename=f"Подписанные_{short}.zip"),
                caption=f"📦 {company.get('short_name')}: {len(downloaded)} документ(ов){note}"
            )
        else:
            await cb.message.answer("❌ Не удалось скачать ни одного файла из Telegram.")
    finally:
        try_remove(zip_path, *(tmp for tmp, _ in downloaded))
        try:
            await status.delete()
        except Exception:
            pass

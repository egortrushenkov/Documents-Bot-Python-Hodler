"""
Полный FSM-флоу создания акта.
Шаги: тип → компания → реквизиты сделки (12 полей) → подтверждение → генерация.
"""
import asyncio
import json
import os
from datetime import date, datetime
from aiogram import Router, F
from aiogram.types import Message, CallbackQuery, FSInputFile
from aiogram.fsm.context import FSMContext
from states import ActForm
from keyboards import (
    act_type_kb, companies_list_kb, va_type_kb, network_kb,
    kvvo_kb, kvvo_manage_kb, BUILTIN_KVVO_CODES,
    skip_kb, confirm_act_kb, edit_act_fields_kb, back_to_main_kb,
    add_tx_kb, split_mode_kb, after_generate_kb
)
import database as db
from services.doc_generator import generate_docx, computed_transactions, _to_float
from services.pdf_converter import convert_to_pdf
from services.cleanup import try_remove
from utils import esc

router = Router()

# ─── Helpers ──────────────────────────────────────────────────────────────────

TODAY = lambda: date.today().strftime("%d.%m.%Y")

FIELD_LABELS = {
    "deal_number":     "Номер заявки",
    "deal_date":       "Дата заявки",
    "va_type":         "Тип ВА",
    "network":         "Сеть",
    "va_amount":       "Сумма ВА",
    "fiat_amount":     "Сумма RUB",
    "exchange_rate":   "Курс обмена",
    "kvvo":            "КВВО",
    "client_wallet":   "Кошелёк клиента",
    "operator_wallet": "Кошелёк оператора",
    "tx_hash":         "Хэш транзакции",
    "commission_fiat": "Комиссия в RUB",
    "commission_va":   "Комиссия в ВА",
    "execution_date":  "Дата исполнения",
}


DIRECTION_LABELS = {
    "sell":    "📤 Продаём ВА клиенту (покупка у нас)",
    "buy":     "📥 Покупаем ВА у клиента (продажа нам)",
    "invoice": "🧾 Счёт-заявка на покупку клиентом",
}


def _tests_sum(data: dict) -> float:
    """Сумма ВА уже введённых тест-транзакций (без остатка)."""
    return sum(_to_float(t.get("va_amount", 0)) for t in data.get("transactions", []))


def _remainder(data: dict) -> float:
    """Остаток ВА = общая сумма минус введённые тесты."""
    return _to_float(data.get("va_amount", 0)) - _tests_sum(data)


def _fmt(n: float) -> str:
    """Аккуратный формат числа: без хвостовых нулей."""
    return f"{n:.2f}".rstrip("0").rstrip(".")


def deal_summary(data: dict, client: dict) -> str:
    act_type  = data.get("act_type", "sell")
    direction = DIRECTION_LABELS.get(act_type, act_type)
    doc_word  = "счёта" if act_type == "invoice" else "акта"
    va_type   = data.get("va_type", "")

    lines = [
        f"<b>📄 Сводка {doc_word}</b>\n",
        f"<b>Тип:</b> {direction}",
        f"<b>Клиент:</b> {client.get('short_name','—')}",
        f"",
        f"<b>Номер заявки:</b> №{data.get('deal_number','—')}",
        f"<b>Дата заявки:</b> {data.get('deal_date','—')}",
        f"<b>Дата исполнения:</b> {data.get('execution_date','—')}",
        f"",
        f"<b>Актив:</b> {data.get('va_type','—')} ({data.get('network','—')})",
        f"<b>Сумма ВА:</b> {data.get('va_amount','—')} {va_type}",
        f"<b>Сумма RUB:</b> {data.get('fiat_amount','—')} RUB",
        f"<b>Курс:</b> {data.get('exchange_rate','—')}",
        f"<b>КВВО:</b> {data.get('kvvo','—')}",
    ]

    # Разбивка на транзакции (тесты + остаток) с рублями по курсу
    rows = computed_transactions(data) if act_type != "invoice" else []
    if len(rows) > 1:
        lines.append(f"\n<b>Транзакций: {len(rows)}</b>")
        for i, t in enumerate(rows, 1):
            lines.append(
                f"  {i}) {t['va_amount']} {va_type} = {_fmt(t['fiat_amount'])} RUB — "
                f"<code>{t.get('tx_hash','—')}</code>"
            )

    lines += [
        f"",
        f"<b>Кошелёк клиента:</b>\n<code>{data.get('client_wallet','—')}</code>",
        f"<b>Кошелёк оператора:</b>\n<code>{data.get('operator_wallet','—')}</code>",
    ]
    if len(rows) <= 1 and act_type != "invoice":
        lines.append(f"<b>Хэш:</b>\n<code>{data.get('tx_hash','—')}</code>")
    lines += [
        f"",
        f"<b>Комиссия (RUB):</b> {data.get('commission_fiat','0%')}",
        f"<b>Комиссия (ВА):</b> {data.get('commission_va','0%')}",
    ]
    return "\n".join(lines)


# ─── Entry point ──────────────────────────────────────────────────────────────

@router.callback_query(F.data == "menu:create_act")
async def start_create_act(cb: CallbackQuery, state: FSMContext):
    await state.clear()
    await state.set_state(ActForm.select_type)
    await cb.message.edit_text(
        "📋 <b>Создание акта</b>\n\nВыберите тип операции:",
        reply_markup=act_type_kb(),
        parse_mode="HTML"
    )
    await cb.answer()


# ─── Step 1: Type ─────────────────────────────────────────────────────────────

@router.callback_query(ActForm.select_type, F.data.startswith("act_type:"))
async def step_type(cb: CallbackQuery, state: FSMContext):
    act_type = cb.data.split(":")[1]  # sell | buy
    await state.update_data(act_type=act_type)
    await state.set_state(ActForm.select_company)

    companies = await db.get_all_companies()
    if not companies:
        await cb.message.edit_text(
            "⚠️ Нет ни одной компании в базе.\n"
            "Сначала добавьте компанию через раздел 🏢 Компании.",
            reply_markup=back_to_main_kb()
        )
        await cb.answer()
        return

    await cb.message.edit_text(
        "Выберите компанию-клиента:",
        reply_markup=companies_list_kb(companies, mode="select")
    )
    await cb.answer()


# ─── Step 2: Company ──────────────────────────────────────────────────────────

@router.callback_query(ActForm.select_company, F.data.startswith("sel_company:"))
async def step_company(cb: CallbackQuery, state: FSMContext):
    cid = int(cb.data.split(":")[1])
    client = await db.get_company(cid)
    if not client:
        await cb.answer("Компания не найдена", show_alert=True)
        return

    # Pre-fill client wallet from company
    await state.update_data(
        company_id=cid,
        client_wallet=client.get("wallet", ""),
    )

    # Pre-fill operator wallet from settings
    op = await db.get_all_settings()
    await state.update_data(operator_wallet=op.get("wallet", ""))

    # Нумерация: у каждого клиента своя (акты и счета отдельно).
    # Если истории по клиенту ещё нет — предлагаем общий счётчик.
    data = await state.get_data()
    kind = "invoice" if data.get("act_type") == "invoice" else "act"
    company_next = await db.peek_company_number(cid, kind)
    if company_next is not None:
        next_num = company_next
        hint = f"Следующий номер для этого клиента: <b>{next_num}</b>"
    else:
        next_num = await db.peek_next_number()
        hint = (f"По этому клиенту истории ещё нет — предлагаю общий номер: <b>{next_num}</b>\n"
                f"<i>Введите правильный номер один раз, дальше бот запомнит нумерацию клиента.</i>")
    await state.update_data(deal_number=str(next_num))
    await state.set_state(ActForm.deal_number)

    await cb.message.edit_text(
        f"✅ Клиент: <b>{client['short_name']}</b>\n\n"
        f"<b>Шаг: Номер заявки</b>\n"
        f"{hint}\n\n"
        f"Введите номер или нажмите «Использовать»:",
        reply_markup=skip_kb("skip:deal_number", f"Использовать №{next_num}"),
        parse_mode="HTML"
    )
    await cb.answer()


# ─── Step 3: Deal number ──────────────────────────────────────────────────────

@router.callback_query(ActForm.deal_number, F.data == "skip:deal_number")
async def skip_deal_number(cb: CallbackQuery, state: FSMContext):
    data = await state.get_data()
    num = data.get("deal_number", "")
    # Счётчики двигаются при генерации документов — брошенный черновик номер не сжигает
    await _ask_deal_date(cb.message.edit_text, state, num)
    await cb.answer()


@router.message(ActForm.deal_number)
async def input_deal_number(msg: Message, state: FSMContext):
    val = msg.text.strip()
    await state.update_data(deal_number=val)
    await _ask_deal_date(msg.answer, state, val)


async def _ask_deal_date(answer_fn, state, deal_number):
    today = TODAY()
    await state.update_data(deal_date=today)
    await state.set_state(ActForm.deal_date)
    await answer_fn(
        f"<b>Шаг: Дата заявки</b>\n"
        f"Сегодня: <b>{today}</b>\n\n"
        f"Введите дату (ДД.ММ.ГГГГ) или нажмите «Сегодня»:",
        reply_markup=skip_kb("skip:deal_date", f"Сегодня ({today})"),
        parse_mode="HTML"
    )


# ─── Step 4: Deal date ────────────────────────────────────────────────────────

@router.callback_query(ActForm.deal_date, F.data == "skip:deal_date")
async def skip_deal_date(cb: CallbackQuery, state: FSMContext):
    await _ask_va_type(cb.message.edit_text, state)
    await cb.answer()


def _valid_date(val: str) -> bool:
    try:
        datetime.strptime(val, "%d.%m.%Y")
        return True
    except ValueError:
        return False


@router.message(ActForm.deal_date)
async def input_deal_date(msg: Message, state: FSMContext):
    val = msg.text.strip()
    if _valid_date(val):
        await state.update_data(deal_date=val, execution_date=val)
        await _ask_va_type(msg.answer, state)
    else:
        await msg.answer("❌ Формат: ДД.ММ.ГГГГ — например, 12.04.2026")


async def _ask_va_type(answer_fn, state):
    await state.set_state(ActForm.va_type)
    await answer_fn(
        "<b>Шаг: Тип виртуального актива</b>\nВыберите или введите свой:",
        reply_markup=va_type_kb(),
        parse_mode="HTML"
    )


# ─── Step 5: VA type ─────────────────────────────────────────────────────────

@router.callback_query(ActForm.va_type, F.data.startswith("va_type:"))
async def step_va_type(cb: CallbackQuery, state: FSMContext):
    val = cb.data.split(":", 1)[1]
    if val == "custom":
        await cb.message.edit_text("Введите тип актива (например: USDT, BTC):")
        await cb.answer()
        return
    await state.update_data(va_type=val)
    await _ask_network(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.va_type)
async def input_va_type(msg: Message, state: FSMContext):
    await state.update_data(va_type=msg.text.strip().upper())
    await _ask_network(msg.answer, state)


async def _ask_network(answer_fn, state):
    await state.set_state(ActForm.network)
    await answer_fn(
        "<b>Шаг: Сеть (blockchain)</b>\nВыберите или введите свою:",
        reply_markup=network_kb(),
        parse_mode="HTML"
    )


# ─── Step 6: Network ─────────────────────────────────────────────────────────

@router.callback_query(ActForm.network, F.data.startswith("network:"))
async def step_network(cb: CallbackQuery, state: FSMContext):
    val = cb.data.split(":", 1)[1]
    if val == "custom":
        await cb.message.edit_text("Введите название сети (например: TRC-20, ERC-20):")
        await cb.answer()
        return
    await state.update_data(network=val)
    await _ask_va_amount(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.network)
async def input_network(msg: Message, state: FSMContext):
    await state.update_data(network=msg.text.strip())
    await _ask_va_amount(msg.answer, state)


async def _ask_va_amount(answer_fn, state):
    data = await state.get_data()
    await state.set_state(ActForm.va_amount)
    await answer_fn(
        f"<b>Шаг: Сумма виртуального актива</b>\n"
        f"Актив: {data.get('va_type','ВА')}\n\n"
        f"Введите сумму (например: 6287.726):",
        parse_mode="HTML"
    )


# ─── Step 7: VA amount ────────────────────────────────────────────────────────

@router.message(ActForm.va_amount)
async def input_va_amount(msg: Message, state: FSMContext):
    val = msg.text.strip().replace(",", ".")
    await state.update_data(va_amount=val)
    await state.set_state(ActForm.fiat_amount)
    await msg.answer(
        "<b>Шаг: Сумма в рублях (RUB)</b>\n"
        "Введите сумму (например: 500000):",
        parse_mode="HTML"
    )


# ─── Step 8: Fiat amount ──────────────────────────────────────────────────────

@router.message(ActForm.fiat_amount)
async def input_fiat_amount(msg: Message, state: FSMContext):
    val = msg.text.strip().replace(" ", "").replace(",", ".")
    await state.update_data(fiat_amount=val)
    data = await state.get_data()

    # Auto-calculate rate if both amounts provided
    try:
        va  = float(data.get("va_amount","0").replace(",","."))
        rub = float(val)
        rate = round(rub / va, 2) if va else 0
        rate_str = str(rate).replace(".", ",")
        await state.update_data(exchange_rate=rate_str)
    except Exception:
        rate_str = ""

    await state.set_state(ActForm.exchange_rate)
    hint = f"\n<i>Автовычисленный курс: {rate_str}</i>" if rate_str else ""
    await msg.answer(
        f"<b>Шаг: Курс обмена ВА к RUB</b>{hint}\n\n"
        f"Введите курс или нажмите «Использовать» авторасчёт:",
        reply_markup=skip_kb("skip:exchange_rate", f"Использовать {rate_str}") if rate_str else None,
        parse_mode="HTML"
    )


# ─── Step 9: Exchange rate ────────────────────────────────────────────────────

@router.callback_query(ActForm.exchange_rate, F.data == "skip:exchange_rate")
async def skip_rate(cb: CallbackQuery, state: FSMContext):
    await _ask_kvvo(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.exchange_rate)
async def input_rate(msg: Message, state: FSMContext):
    await state.update_data(exchange_rate=msg.text.strip())
    await _ask_kvvo(msg.answer, state)


KVVO_PROMPT = "<b>Шаг: КВВО (код вида валютной операции)</b>\nВыберите или введите свой:"


async def _custom_kvvo() -> list:
    """Сохранённые пользователем коды (без встроенных)."""
    codes = await db.get_kvvo_codes()
    return [c for c in codes if c not in BUILTIN_KVVO_CODES]


async def _ask_kvvo(answer_fn, state):
    await state.set_state(ActForm.kvvo)
    await answer_fn(KVVO_PROMPT, reply_markup=kvvo_kb(await _custom_kvvo()), parse_mode="HTML")


# ─── Step 10: KVVO ───────────────────────────────────────────────────────────

@router.callback_query(ActForm.kvvo, F.data.startswith("kvvo:"))
async def step_kvvo(cb: CallbackQuery, state: FSMContext):
    val = cb.data.split(":", 1)[1]
    if val == "custom":
        await cb.message.edit_text("Введите код КВВО (он сохранится в списке):")
        await cb.answer()
        return
    if val == "manage":
        await cb.message.edit_text(
            "Удалить свой КВВО:", reply_markup=kvvo_manage_kb(await _custom_kvvo())
        )
        await cb.answer()
        return
    if val == "back":
        await cb.message.edit_text(
            KVVO_PROMPT, reply_markup=kvvo_kb(await _custom_kvvo()), parse_mode="HTML"
        )
        await cb.answer()
        return
    await state.update_data(kvvo=val)
    await _ask_client_wallet(cb.message.edit_text, state)
    await cb.answer()


@router.callback_query(ActForm.kvvo, F.data.startswith("kvvo_del:"))
async def delete_kvvo(cb: CallbackQuery, state: FSMContext):
    code = cb.data.split(":", 1)[1]
    await db.delete_kvvo(code)
    custom = await _custom_kvvo()
    if custom:
        await cb.message.edit_text("Удалить свой КВВО:", reply_markup=kvvo_manage_kb(custom))
    else:
        await cb.message.edit_text(KVVO_PROMPT, reply_markup=kvvo_kb(custom), parse_mode="HTML")
    await cb.answer(f"Удалён {code}")


@router.message(ActForm.kvvo)
async def input_kvvo(msg: Message, state: FSMContext):
    code = msg.text.strip()
    if code and code not in BUILTIN_KVVO_CODES:
        await db.add_kvvo(code)   # авто-сохранение для будущих сделок
    await state.update_data(kvvo=code)
    await _ask_client_wallet(msg.answer, state)


async def _ask_client_wallet(answer_fn, state):
    data = await state.get_data()
    current = data.get("client_wallet", "")
    await state.set_state(ActForm.client_wallet)
    await answer_fn(
        f"<b>Шаг: Кошелёк клиента</b>\n"
        f"Из карточки компании: <code>{current}</code>\n\n"
        f"Введите другой адрес или нажмите «Использовать»:",
        reply_markup=skip_kb("skip:client_wallet", "Из карточки компании"),
        parse_mode="HTML"
    )


# ─── Step 11: Client wallet ───────────────────────────────────────────────────

@router.callback_query(ActForm.client_wallet, F.data == "skip:client_wallet")
async def skip_client_wallet(cb: CallbackQuery, state: FSMContext):
    await _ask_operator_wallet(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.client_wallet)
async def input_client_wallet(msg: Message, state: FSMContext):
    await state.update_data(client_wallet=msg.text.strip())
    await _ask_operator_wallet(msg.answer, state)


async def _ask_operator_wallet(answer_fn, state):
    data = await state.get_data()
    current = data.get("operator_wallet", "")
    await state.set_state(ActForm.operator_wallet)
    await answer_fn(
        f"<b>Шаг: Кошелёк оператора</b>\n"
        f"Из настроек: <code>{current}</code>\n\n"
        f"Введите другой адрес или нажмите «Использовать»:",
        reply_markup=skip_kb("skip:operator_wallet", "Из настроек"),
        parse_mode="HTML"
    )


# ─── Step 12: Operator wallet ─────────────────────────────────────────────────

async def _after_operator_wallet(answer_fn, state):
    """Счёт-заявка не дробится на транзакции — сразу к комиссии."""
    data = await state.get_data()
    if data.get("act_type") == "invoice":
        await _ask_commission(answer_fn, state)
    else:
        await _ask_split_mode(answer_fn, state)


@router.callback_query(ActForm.operator_wallet, F.data == "skip:operator_wallet")
async def skip_op_wallet(cb: CallbackQuery, state: FSMContext):
    await _after_operator_wallet(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.operator_wallet)
async def input_op_wallet(msg: Message, state: FSMContext):
    await state.update_data(operator_wallet=msg.text.strip())
    await _after_operator_wallet(msg.answer, state)


# ─── Step 13: транзакции (одна / тест + остаток) ──────────────────────────────

async def _ask_split_mode(answer_fn, state):
    data = await state.get_data()
    await state.set_state(ActForm.split_mode)
    await answer_fn(
        f"<b>Шаг: Транзакции</b>\n"
        f"Общая сумма: <b>{data.get('va_amount','—')} {data.get('va_type','')}</b>\n\n"
        f"Перевод одной транзакцией или разбить на части (например тест + остаток)?",
        reply_markup=split_mode_kb(),
        parse_mode="HTML",
    )


# — одной транзакцией —
@router.callback_query(ActForm.split_mode, F.data == "tx:single")
async def split_single(cb: CallbackQuery, state: FSMContext):
    await state.set_state(ActForm.tx_one_hash)
    await cb.message.edit_text(
        "<b>Хэш транзакции</b>\n"
        "Введите tx hash (или <code>-</code> если ещё нет):",
        reply_markup=skip_kb("tx:one_skip", "Пропустить (-)"),
        parse_mode="HTML",
    )
    await cb.answer()


async def _finish_single(state, tx_hash: str):
    # одна транзакция = вся сумма; храним в основном поле (для правок) и списком
    data = await state.get_data()
    await state.update_data(
        tx_hash=tx_hash,
        transactions=[{"va_amount": data.get("va_amount", ""), "tx_hash": tx_hash}],
    )


@router.callback_query(ActForm.tx_one_hash, F.data == "tx:one_skip")
async def single_skip_hash(cb: CallbackQuery, state: FSMContext):
    await _finish_single(state, "-")
    await _ask_commission(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.tx_one_hash)
async def single_hash(msg: Message, state: FSMContext):
    await _finish_single(state, msg.text.strip())
    await _ask_commission(msg.answer, state)


# — разбивка: тест(ы) + остаток —
@router.callback_query(ActForm.split_mode, F.data == "tx:split")
async def split_start(cb: CallbackQuery, state: FSMContext):
    await state.update_data(transactions=[])   # сюда копятся тесты
    await _ask_add_tx(cb.message.edit_text, state)
    await cb.answer()


async def _ask_add_tx(answer_fn, state):
    data    = await state.get_data()
    va_type = data.get("va_type", "")
    total   = _to_float(data.get("va_amount", 0))
    tests   = data.get("transactions", [])
    rem     = _remainder(data)
    await state.set_state(ActForm.add_tx)
    lines = [f"<b>Разбивка транзакций</b>", f"Всего: {_fmt(total)} {va_type}"]
    for i, t in enumerate(tests, 1):
        lines.append(f"  тест {i}) {t.get('va_amount','—')} {va_type} — <code>{t.get('tx_hash','—')}</code>")
    lines.append(f"<b>Остаток: {_fmt(rem)} {va_type}</b>")
    lines.append("\nДобавьте тест-транзакцию или завершите — остаток уйдёт отдельной строкой.")
    await answer_fn("\n".join(lines), reply_markup=add_tx_kb(f"{_fmt(rem)} {va_type}"), parse_mode="HTML")


@router.callback_query(ActForm.add_tx, F.data == "tx:add")
async def add_test_start(cb: CallbackQuery, state: FSMContext):
    data = await state.get_data()
    rem  = _remainder(data)
    await state.set_state(ActForm.extra_va)
    await cb.message.edit_text(
        f"<b>Тест-транзакция — сумма {data.get('va_type','ВА')}</b>\n"
        f"Должна быть меньше остатка <b>{_fmt(rem)}</b>.\n\n"
        f"Введите сумму:",
        parse_mode="HTML",
    )
    await cb.answer()


@router.message(ActForm.extra_va)
async def add_test_va(msg: Message, state: FSMContext):
    data = await state.get_data()
    rem  = _remainder(data)
    val  = msg.text.strip().replace(",", ".").replace(" ", "")
    try:
        amount = float(val)
    except ValueError:
        await msg.answer("❌ Введите число, например: 100")
        return
    if amount <= 0:
        await msg.answer("❌ Сумма должна быть больше 0.")
        return
    if amount >= rem:
        await msg.answer(
            f"❌ Сумма теста должна быть меньше остатка ({_fmt(rem)}) — "
            f"остаток уйдёт отдельной строкой."
        )
        return
    await state.update_data(_extra_va=val)
    await state.set_state(ActForm.extra_tx_hash)
    await msg.answer(
        "<b>Тест-транзакция — хэш</b>\n"
        "Введите tx hash (или <code>-</code> если ещё нет):",
        reply_markup=skip_kb("tx:extra_skip_hash", "Пропустить (-)"),
        parse_mode="HTML",
    )


async def _append_test(state, tx_hash: str):
    data = await state.get_data()
    txs  = list(data.get("transactions", []))
    txs.append({"va_amount": data.get("_extra_va", ""), "tx_hash": tx_hash})
    await state.update_data(transactions=txs)


@router.callback_query(ActForm.extra_tx_hash, F.data == "tx:extra_skip_hash")
async def add_test_skip_hash(cb: CallbackQuery, state: FSMContext):
    await _append_test(state, "-")
    await _ask_add_tx(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.extra_tx_hash)
async def add_test_hash(msg: Message, state: FSMContext):
    await _append_test(state, msg.text.strip())
    await _ask_add_tx(msg.answer, state)


@router.callback_query(ActForm.add_tx, F.data == "tx:done")
async def split_done(cb: CallbackQuery, state: FSMContext):
    data = await state.get_data()
    rem  = _remainder(data)
    if rem <= 0:
        await cb.answer("Остаток нулевой — уберите лишние тесты", show_alert=True)
        return
    await state.update_data(_remainder_va=_fmt(rem))
    await state.set_state(ActForm.remainder_hash)
    await cb.message.edit_text(
        f"<b>Хэш перевода остатка ({_fmt(rem)} {data.get('va_type','')})</b>\n"
        f"Введите tx hash (или <code>-</code> если ещё нет):",
        reply_markup=skip_kb("tx:rem_skip", "Пропустить (-)"),
        parse_mode="HTML",
    )
    await cb.answer()


async def _finish_split(state, tx_hash: str):
    data = await state.get_data()
    txs  = list(data.get("transactions", []))   # тесты
    txs.append({"va_amount": data.get("_remainder_va", ""), "tx_hash": tx_hash})  # остаток последним
    await state.update_data(transactions=txs)


@router.callback_query(ActForm.remainder_hash, F.data == "tx:rem_skip")
async def remainder_skip_hash(cb: CallbackQuery, state: FSMContext):
    await _finish_split(state, "-")
    await _ask_commission(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.remainder_hash)
async def remainder_input_hash(msg: Message, state: FSMContext):
    await _finish_split(state, msg.text.strip())
    await _ask_commission(msg.answer, state)


async def _ask_commission(answer_fn, state):
    await state.set_state(ActForm.commission_fiat)
    await state.update_data(commission_fiat="0%", commission_va="0%")
    await answer_fn(
        "<b>Шаг: Комиссия в RUB (%)</b>\n"
        "Введите значение (например: 1.5%) или нажмите «0%»:",
        reply_markup=skip_kb("skip:commission_fiat", "0%"),
        parse_mode="HTML"
    )


# ─── Step 14: Commission fiat ─────────────────────────────────────────────────

@router.callback_query(ActForm.commission_fiat, F.data == "skip:commission_fiat")
async def skip_comm_fiat(cb: CallbackQuery, state: FSMContext):
    await _ask_commission_va(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.commission_fiat)
async def input_comm_fiat(msg: Message, state: FSMContext):
    await state.update_data(commission_fiat=msg.text.strip())
    await _ask_commission_va(msg.answer, state)


async def _ask_commission_va(answer_fn, state):
    await state.set_state(ActForm.commission_va)
    await answer_fn(
        "<b>Шаг: Комиссия в ВА (%)</b>\n"
        "Введите значение или нажмите «0%»:",
        reply_markup=skip_kb("skip:commission_va", "0%"),
        parse_mode="HTML"
    )


# ─── Step 15: Commission VA ───────────────────────────────────────────────────

@router.callback_query(ActForm.commission_va, F.data == "skip:commission_va")
async def skip_comm_va(cb: CallbackQuery, state: FSMContext):
    await _ask_execution_date(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.commission_va)
async def input_comm_va(msg: Message, state: FSMContext):
    await state.update_data(commission_va=msg.text.strip())
    await _ask_execution_date(msg.answer, state)


async def _ask_execution_date(answer_fn, state):
    data = await state.get_data()
    deal_date = data.get("deal_date", TODAY())
    await state.update_data(execution_date=deal_date)
    await state.set_state(ActForm.execution_date)
    await answer_fn(
        f"<b>Шаг: Дата исполнения акта</b>\n"
        f"По умолчанию = дата заявки: <b>{deal_date}</b>\n\n"
        f"Введите другую дату или нажмите «Использовать»:",
        reply_markup=skip_kb("skip:execution_date", f"= дата заявки ({deal_date})"),
        parse_mode="HTML"
    )


# ─── Step 16: Execution date ──────────────────────────────────────────────────

@router.callback_query(ActForm.execution_date, F.data == "skip:execution_date")
async def skip_exec_date(cb: CallbackQuery, state: FSMContext):
    await _show_confirm(cb.message.edit_text, state)
    await cb.answer()


@router.message(ActForm.execution_date)
async def input_exec_date(msg: Message, state: FSMContext):
    val = msg.text.strip()
    if not _valid_date(val):
        await msg.answer("❌ Формат: ДД.ММ.ГГГГ — например, 12.04.2026")
        return
    await state.update_data(execution_date=val)
    await _show_confirm(msg.answer, state)


async def _show_confirm(answer_fn, state: FSMContext):
    await state.set_state(ActForm.confirm)
    data = await state.get_data()
    client = await db.get_company(data["company_id"])
    await answer_fn(
        deal_summary(data, client),
        reply_markup=confirm_act_kb(),
        parse_mode="HTML"
    )


# ─── Confirmation callbacks ───────────────────────────────────────────────────

@router.callback_query(ActForm.confirm, F.data == "act:confirm_show")
async def reshow_confirm(cb: CallbackQuery, state: FSMContext):
    data = await state.get_data()
    client = await db.get_company(data["company_id"])
    await cb.message.edit_text(
        deal_summary(data, client),
        reply_markup=confirm_act_kb(),
        parse_mode="HTML"
    )
    await cb.answer()


@router.callback_query(ActForm.confirm, F.data == "act:edit_menu")
async def show_edit_menu(cb: CallbackQuery, state: FSMContext):
    await state.set_state(ActForm.edit_field)
    await cb.message.edit_text(
        "Выберите поле для изменения:",
        reply_markup=edit_act_fields_kb()
    )
    await cb.answer()


@router.callback_query(ActForm.edit_field, F.data.startswith("edit_act_field:"))
async def edit_act_field(cb: CallbackQuery, state: FSMContext):
    fkey = cb.data.split(":", 1)[1]
    label = FIELD_LABELS.get(fkey, fkey)
    data = await state.get_data()
    current = data.get(fkey, "")
    await state.update_data(editing_field=fkey)
    await state.set_state(ActForm.confirm)  # temporarily back to confirm to catch next message
    # Re-use a generic message state
    await state.set_state(ActForm.edit_field)
    await cb.message.edit_text(
        f"✏️ <b>{label}</b>\n\nТекущее: <code>{current}</code>\n\nВведите новое значение:",
        parse_mode="HTML"
    )
    await cb.answer()


@router.message(ActForm.edit_field)
async def save_edited_field(msg: Message, state: FSMContext):
    data = await state.get_data()
    fkey = data.get("editing_field")
    if fkey:
        await state.update_data(**{fkey: msg.text.strip()})
    await _show_confirm(msg.answer, state)


# ─── Generate ─────────────────────────────────────────────────────────────────

def _date_iso(date_str: str) -> str:
    try:
        return datetime.strptime(date_str.strip(), "%d.%m.%Y").strftime("%Y-%m-%d")
    except (ValueError, AttributeError):
        return ""


@router.callback_query(ActForm.confirm, F.data == "act:generate")
async def generate_act(cb: CallbackQuery, state: FSMContext):
    await cb.answer("⏳ Генерирую документы...")
    data   = await state.get_data()
    client = await db.get_company(data["company_id"])
    op     = await db.get_all_settings()
    custom = await db.get_company_custom(data["company_id"])

    try:
        status_msg = await cb.message.answer("⏳ Создаю DOCX...")

        # python-docx — синхронный и тяжёлый: в поток, чтобы не блокировать бота
        docx_path = await asyncio.to_thread(generate_docx, data, op, client, custom)

        await status_msg.edit_text("⏳ Конвертирую в PDF...")
        pdf_path = None
        try:
            pdf_path = await convert_to_pdf(docx_path)
            has_pdf = True
        except Exception as e:
            has_pdf = False
            pdf_err = str(e)

        act_type  = data.get("act_type","sell")
        doc_word  = "Счёт-заявка" if act_type == "invoice" else "Акт"
        direction = DIRECTION_LABELS.get(act_type, act_type)
        n_tx      = len(data.get("transactions", []))
        tx_line   = f"\nТранзакций: {n_tx}" if act_type != "invoice" and n_tx > 1 else ""
        caption   = (
            f"✅ <b>{doc_word} №{esc(data.get('deal_number'))} от {esc(data.get('deal_date'))}</b>\n"
            f"Тип: {direction}\n"
            f"Клиент: {esc(client.get('short_name'))}{tx_line}"
        )

        msg_docx = await cb.message.answer_document(
            FSInputFile(docx_path, filename=os.path.basename(docx_path)),
            caption=caption + "\n📄 DOCX",
            parse_mode="HTML"
        )

        msg_pdf = None
        if has_pdf:
            msg_pdf = await cb.message.answer_document(
                FSInputFile(pdf_path, filename=os.path.basename(pdf_path)),
                caption=caption + "\n📑 PDF",
                parse_mode="HTML"
            )
        else:
            await cb.message.answer(
                f"⚠️ PDF не создан:\n<code>{esc(pdf_err)}</code>",
                parse_mode="HTML"
            )

        # Журнал сделок: file_id Telegram вместо локальных файлов
        deal_id = await db.add_deal({
            "act_type":        act_type,
            "deal_number":     str(data.get("deal_number", "")),
            "deal_date":       data.get("deal_date", ""),
            "deal_date_iso":   _date_iso(data.get("deal_date", "")),
            "execution_date":  data.get("execution_date", ""),
            "company_id":      data.get("company_id"),
            "client_name":     client.get("short_name", ""),
            "client_inn":      client.get("inn", ""),
            "client_resident": client.get("resident", "Резидент"),
            "va_type":         data.get("va_type", ""),
            "network":         data.get("network", ""),
            "va_amount":       _to_float(data.get("va_amount", 0)),
            "fiat_amount":     _to_float(data.get("fiat_amount", 0)),
            "fiat_currency":   "RUB",
            "exchange_rate":   data.get("exchange_rate", ""),
            "kvvo":            data.get("kvvo", ""),
            "tx_hash":         data.get("tx_hash", "") if not data.get("transactions") or len(data.get("transactions", [])) <= 1 else "",
            "client_wallet":   data.get("client_wallet", ""),
            "operator_wallet": data.get("operator_wallet", ""),
            "commission_fiat": data.get("commission_fiat", ""),
            "commission_va":   data.get("commission_va", ""),
            "transactions":    json.dumps(data.get("transactions", []), ensure_ascii=False),
            "docx_file_id":    msg_docx.document.file_id if msg_docx.document else "",
            "pdf_file_id":     msg_pdf.document.file_id if (msg_pdf and msg_pdf.document) else "",
            "docx_name":       os.path.basename(docx_path),
            "pdf_name":        os.path.basename(pdf_path) if pdf_path else "",
        })

        # Двигаем счётчики номеров (клиентский и общий)
        kind = "invoice" if act_type == "invoice" else "act"
        await db.record_number_used(data["company_id"], kind, data.get("deal_number"))

        # Файлы уже в Telegram — локальные копии не нужны
        try_remove(docx_path, pdf_path)

        await status_msg.delete()
        await state.clear()

        date_warn = ""
        if not _date_iso(data.get("deal_date", "")):
            date_warn = "\n⚠️ Дата заявки не распознана — сделка не попадёт в месячный отчёт ФН."
        await cb.message.answer(
            f"💾 Сделка №{data.get('deal_number')} сохранена в журнал.{date_warn}",
            reply_markup=after_generate_kb(deal_id),
        )

    except FileNotFoundError as e:
        await cb.message.answer(
            f"❌ <b>Шаблон не найден</b>\n\n"
            f"Проверьте, что нужный .docx лежит в папке <code>templates/</code> "
            f"(его можно загрузить через меню 📄 Шаблоны).\n\n"
            f"Детали: {e}",
            parse_mode="HTML"
        )
    except Exception as e:
        await cb.message.answer(
            f"❌ <b>Ошибка генерации</b>\n<code>{e}</code>",
            parse_mode="HTML"
        )


# ─── Reply keyboard shortcut ──────────────────────────────────────────────────

@router.message(F.text == "📋 Создать акт")
async def shortcut_create_act(msg: Message, state: FSMContext):
    await state.clear()
    await state.set_state(ActForm.select_type)
    await msg.answer(
        "📋 <b>Создание акта</b>\n\nВыберите тип операции:",
        reply_markup=act_type_kb(),
        parse_mode="HTML"
    )

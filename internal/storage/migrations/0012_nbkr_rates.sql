-- Курсы НБКР по дням: RUB за 1 сом и USD (сомов за 1 USD).
-- Подтягиваются с сайта НБКР автоматически при формировании отчёта ФН
-- (и командой hodler-bot rates-fetch), сюда же можно вписать вручную.
CREATE TABLE IF NOT EXISTS nbkr_rates (
    date TEXT PRIMARY KEY,          -- YYYY-MM-DD
    rub  REAL DEFAULT 0,            -- рублей за 1 сом
    usd  REAL DEFAULT 0             -- сомов за 1 USD
);

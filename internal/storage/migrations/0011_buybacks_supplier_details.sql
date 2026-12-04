-- Реквизиты поставщиков для отчёта ФН: единый справочник — меняется в одном месте
-- (карточка поставщика), и это же название/ИНН попадает в отчёт.
ALTER TABLE suppliers ADD COLUMN inn      TEXT DEFAULT '';
ALTER TABLE suppliers ADD COLUMN wallet   TEXT DEFAULT '';
ALTER TABLE suppliers ADD COLUMN resident TEXT DEFAULT 'Нерезидент';

-- Откупка: фактический объём купленных USDT (справочно для отчёта) и хэш
-- входящей транзакции (поступление USDT от поставщика).
ALTER TABLE buybacks ADD COLUMN usdt_amount REAL DEFAULT 0;
ALTER TABLE buybacks ADD COLUMN tx_hash     TEXT DEFAULT '';

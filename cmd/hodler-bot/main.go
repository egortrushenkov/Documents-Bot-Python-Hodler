// Hodler Doc Generator Bot (Go).
//
//	hodler-bot                 — запуск бота (миграции БД применяются автоматически)
//	hodler-bot migrate         — только применить миграции и выйти
//	hodler-bot migrate -status — показать состояние миграций
//	hodler-bot backup <файл>   — консистентная копия БД
//	hodler-bot export [-no-env] [файл.tar.gz] — полная копия (БД + шаблоны + .env) для переноса
//	hodler-bot import [-force] [-no-env] <файл.tar.gz> — развернуть копию на новом сервере
//	hodler-bot purge-deals [-treasury] [-yes] — очистить журнал сделок (и остатки с -treasury);
//	                                          компании, реквизиты, нумерация остаются
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hodler-doc-bot/internal/bot"
	"hodler-doc-bot/internal/cleanup"
	"hodler-doc-bot/internal/config"
	"hodler-doc-bot/internal/exchange"
	"hodler-doc-bot/internal/importer"
	"hodler-doc-bot/internal/nbkr"
	"hodler-doc-bot/internal/pdf"
	"hodler-doc-bot/internal/report"
	"hodler-doc-bot/internal/storage"
	"hodler-doc-bot/internal/transfer"
	"hodler-doc-bot/internal/util"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	// import — до открытия БД: файл базы будет заменён
	if cmd == "import" {
		return runImport(ctx, cfg, os.Args[2:])
	}

	st, err := storage.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("открытие БД %s: %w", cfg.DBPath, err)
	}
	defer st.Close()

	switch cmd {
	case "migrate":
		fs := flag.NewFlagSet("migrate", flag.ExitOnError)
		status := fs.Bool("status", false, "показать состояние миграций")
		_ = fs.Parse(os.Args[2:])
		if *status {
			list, err := st.Status(ctx)
			if err != nil {
				return err
			}
			for _, m := range list {
				state := "ожидает"
				if m.AppliedAt != "" {
					state = "применена " + m.AppliedAt
				}
				fmt.Printf("%04d  %-28s %s\n", m.Version, m.Name, state)
			}
			return nil
		}
		n, err := st.Migrate(ctx, cfg.BackupBeforeMigrate)
		if err != nil {
			return err
		}
		fmt.Printf("Применено миграций: %d\n", n)
		return nil
	case "backup":
		if len(os.Args) < 3 {
			return fmt.Errorf("укажите путь: hodler-bot backup data/backup.db")
		}
		return st.BackupTo(ctx, os.Args[2])
	case "export":
		return runExport(ctx, cfg, st, os.Args[2:])
	case "purge-deals":
		return runPurge(ctx, cfg, st, os.Args[2:])
	case "import-buybacks":
		return runImportBuybacks(ctx, cfg, st, os.Args[2:])
	case "import-deals":
		return runImportDeals(ctx, cfg, st, os.Args[2:])
	case "import-hashes":
		return runImportHashes(ctx, cfg, st, os.Args[2:])
	case "report-fn":
		return runReportFN(ctx, cfg, st, os.Args[2:])
	case "rates-fetch":
		return runRatesFetch(ctx, cfg, st, os.Args[2:])
	case "close-deals":
		return runCloseDeals(ctx, cfg, st, os.Args[2:])
	case "unclose-deals":
		return runUncloseDeals(ctx, cfg, st, os.Args[2:])
	case "deals-no-hash":
		return runDealsNoHash(ctx, cfg, st, os.Args[2:])
	case "", "run":
	default:
		return fmt.Errorf("неизвестная команда %q (run | migrate [-status] | backup <файл> | export | import | purge-deals | import-buybacks | import-deals | import-hashes | report-fn | rates-fetch | close-deals | unclose-deals | deals-no-hash)", cmd)
	}

	if cfg.BotToken == "" {
		return fmt.Errorf("BOT_TOKEN не задан в .env")
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		return err
	}
	slog.Info("Миграции БД...")
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}

	if len(cfg.AdminIDs) == 0 {
		slog.Warn("⚠️ ADMIN_IDS не задан — бот отвечает ЛЮБОМУ пользователю Telegram! Укажите ID сотрудников в .env")
	} else {
		slog.Info("Доступ ограничен", "users", len(cfg.AdminIDs))
	}
	app, err := bot.New(cfg, st)
	if err != nil {
		return err
	}
	// Фоновая автоочистка сгенерированных файлов и временных профилей LibreOffice
	go cleanup.Loop(ctx, cfg.OutputDir,
		time.Duration(cfg.CleanupMaxAgeHours)*time.Hour,
		time.Duration(cfg.CleanupIntervalMin)*time.Minute)

	slog.Info("Бот запущен. Ожидание сообщений...")
	app.Run(ctx)
	slog.Info("Остановлен")
	return nil
}

func runExport(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	noEnv := fs.Bool("no-env", false, "не включать .env (секреты) в архив")
	envFile := fs.String("env", ".env", "путь к .env")
	_ = fs.Parse(args)
	dst := fs.Arg(0)
	if dst == "" {
		dst = filepath.Join(filepath.Dir(cfg.DBPath),
			fmt.Sprintf("hodler-export-%s.tar.gz", time.Now().Format("20060102-150405")))
	}
	res, err := transfer.Export(ctx, cfg, st, dst, transfer.ExportOptions{EnvFile: *envFile, NoEnv: *noEnv})
	if err != nil {
		return err
	}
	fmt.Printf("Готово: %s (%d КБ, файлов: %d)\n", res.Path, res.Size/1024, res.Files)
	switch res.EnvSource {
	case "file":
		fmt.Println(".env: взят из файла " + *envFile)
	case "environment":
		fmt.Println(".env: файла нет — собран из переменных окружения (Docker env_file)")
	default:
		fmt.Println(".env: не включён")
	}
	if res.EnvSource != "none" {
		fmt.Println("⚠️  В архиве BOT_TOKEN — передавайте его только по защищённому каналу (scp/ssh) и удалите после переноса.")
	}
	return nil
}

func runImport(ctx context.Context, cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	force := fs.Bool("force", false, "заменить существующие БД и .env (старые сохраняются как *.before-import-*)")
	noEnv := fs.Bool("no-env", false, "не записывать .env из архива")
	envFile := fs.String("env", ".env", "куда записать .env")
	_ = fs.Parse(args)
	if fs.Arg(0) == "" {
		return fmt.Errorf("укажите архив: hodler-bot import hodler-export-....tar.gz")
	}
	res, err := transfer.Import(cfg, fs.Arg(0), transfer.ImportOptions{EnvFile: *envFile, Force: *force, NoEnv: *noEnv})
	if err != nil {
		return err
	}
	fmt.Printf("Копия от %s (сервер %s) развёрнута:\n", res.Manifest.CreatedAt, res.Manifest.Host)
	fmt.Printf("  БД:      %s\n  Шаблоны: %d файл(ов) в %s\n", res.DB, res.Templates, cfg.TemplatesDir)
	if res.Env != "" {
		fmt.Printf("  .env:    %s\n", res.Env)
	}
	for _, p := range res.Saved {
		fmt.Printf("  прежний файл сохранён: %s\n", p)
	}
	// Копия могла быть снята более старой версией бота — догоняем схему
	st, err := storage.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := st.Migrate(ctx, false)
	if err != nil {
		return err
	}
	if n > 0 {
		fmt.Printf("  применено миграций: %d\n", n)
	}
	fmt.Println("Можно запускать бота.")
	return nil
}

func runPurge(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("purge-deals", flag.ExitOnError)
	yes := fs.Bool("yes", false, "подтвердить удаление")
	treasury := fs.Bool("treasury", false, "удалить и остатки: начальный остаток, выводы, выплаты рефералам")
	_ = fs.Parse(args)
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	var deals, signed, buybacks, ops int
	db := st.DB()
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM deals").Scan(&deals)
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM signed_docs WHERE deal_id IS NOT NULL").Scan(&signed)
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM buybacks").Scan(&buybacks)
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM treasury_ops").Scan(&ops)
	fmt.Printf("Будет удалено: сделок — %d, подписанных документов — %d, откупок — %d.\n", deals, signed, buybacks)
	if *treasury {
		fmt.Printf("И остатки: начальный остаток и ручные операции (выводы, выплаты рефералам) — %d записей.\n", ops)
	} else if ops > 0 {
		fmt.Printf("Остатки (начальный остаток и %d операций) НЕ удаляются — добавьте -treasury, чтобы сбросить и их.\n", ops)
	}
	fmt.Println("Останутся: компании, поставщики, рефералы, реквизиты, кошельки, шаблоны, свои переменные, КВВО, нумерация.")
	if !*yes {
		fmt.Println("Чтобы удалить, повторите с флагом -yes (перед удалением будет сделана резервная копия).")
		return nil
	}
	backup := fmt.Sprintf("%s.before-purge-%s", cfg.DBPath, time.Now().Format("20060102-150405"))
	if err := st.BackupTo(ctx, backup); err != nil {
		return fmt.Errorf("резервная копия: %w", err)
	}
	fmt.Println("Резервная копия:", backup)
	d, s, err := st.PurgeDeals(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Готово: удалено сделок — %d, подписанных документов — %d.\n", d, s)
	if *treasury {
		n, err := st.PurgeTreasury(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("Остатки сброшены: удалено записей — %d. Задайте начальный остаток в боте: 💰 Остатки → 📥 Начальный остаток.\n", n)
	}
	return nil
}

// ─── Импорт откупок из CSV ────────────────────────────────────────────────────

// runImportBuybacks — заводит откупки из CSV (Дата;Поставщик;ИНН;USDT;RUB;Курс;Хэш;Заметка).
// Поставщики создаются в справочнике (с ИНН), дубли по дата+поставщик+сумма пропускаются.
func runImportBuybacks(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("import-buybacks", flag.ExitOnError)
	dry := fs.Bool("dry-run", false, "только показать, что будет добавлено")
	force := fs.Bool("force", false, "добавить, даже если за месяц уже есть откупки")
	_ = fs.Parse(args)
	if fs.Arg(0) == "" {
		return fmt.Errorf("укажите CSV: hodler-bot import-buybacks откупки.csv")
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	res, err := importer.ImportBuybacks(ctx, st, fs.Arg(0), *dry, *force)
	if err != nil {
		return err
	}
	if *dry {
		fmt.Printf("DRY-RUN: будет добавлено откупок — %d, уже есть — %d\n", res.Added, res.Skipped)
	} else {
		fmt.Printf("Добавлено откупок — %d, уже было — %d (поставщиков с ИНН: %d)\n",
			res.Added, res.Skipped, res.SuppliersWithINN)
	}
	return nil
}

// ─── Массовая простановка хэшей из CSV ───────────────────────────────────────

// runImportHashes — проставляет хэши в сделки и откупки по CSV.
// CSV: Дата;Тип;Контрагент;Заявка;USDT;RUB;Курс;Хэш (TxID);Источник хэша
func runImportHashes(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("import-hashes", flag.ExitOnError)
	dry := fs.Bool("dry-run", false, "только показать, что будет обновлено")
	closeDeals := fs.Bool("close", true, "закрыть совпавшие сделки: оплата получена, USDT, акт")
	_ = fs.Parse(args)
	if fs.Arg(0) == "" {
		return fmt.Errorf("укажите CSV: hodler-bot import-hashes хэши.csv")
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	res, err := importer.ImportHashes(ctx, st, fs.Arg(0), *dry, *closeDeals)
	if err != nil {
		return err
	}
	if *dry {
		fmt.Printf("DRY-RUN: сделок — %d, откупок — %d, не найдено — %d, закроется «ждёт акта» — %d\n",
			res.Deals, res.Buybacks, res.NotFound, res.Closed)
	} else {
		fmt.Printf("Хэши проставлены: сделок — %d, откупок — %d, не найдено — %d; закрыто «ждёт акта» — %d\n",
			res.Deals, res.Buybacks, res.NotFound, res.Closed)
	}
	if len(res.Unmatched) > 0 {
		fmt.Println("Не нашлось в базе (проверьте номера/даты/суммы):")
		for _, line := range res.Unmatched {
			fmt.Println("  " + line)
		}
	}
	return nil
}

// ─── Отчёт ФН из командной строки ────────────────────────────────────────────

// runReportFN — собирает эталонный отчёт ФН (12 листов) за месяц,
// с -pdf дополнительно конвертирует в PDF через LibreOffice.
func runReportFN(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("report-fn", flag.ExitOnError)
	month := fs.String("month", time.Now().Format("2006-01"), "месяц YYYY-MM")
	out := fs.String("out", cfg.OutputDir, "каталог для файлов")
	doPDF := fs.Bool("pdf", false, "ещё и PDF (LibreOffice)")
	token := fs.String("token", "", "Bearer token админки биржи — добавить конвертации/физлиц в отчёт")
	_ = fs.Parse(args)
	if fs.Arg(0) != "" {
		*month = fs.Arg(0)
	}
	if _, err := time.Parse("2006-01", *month); err != nil {
		return fmt.Errorf("месяц в формате YYYY-MM, например 2026-11")
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	deals, err := st.DealsForMonth(ctx, *month)
	if err != nil {
		return err
	}
	var reportable []*storage.Deal
	for _, d := range deals {
		if (d.ActType == "sell" || d.ActType == "buy") && d.Completed() {
			reportable = append(reportable, d)
		}
	}
	buybacks, err := st.BuybacksForReportMonth(ctx, *month)
	if err != nil {
		return err
	}
	companies, err := st.Companies(ctx)
	if err != nil {
		return err
	}
	settings, err := st.Settings(ctx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	// Курсы НБКР: из базы, недостающие — автоматически с сайта НБКР.
	rates, err := nbkr.EnsureMonthRates(ctx, st, *month)
	if err != nil {
		fmt.Printf("⚠️ курсы НБКР не обновлены (%v) — отчёт по встроенным курсам\n", err)
	}
	path := filepath.Join(*out, "ФН_"+*month+".xlsx")
	var extraBuy, extraSale []report.ExtraRow
	if *token != "" {
		buy, sell, err := exchange.Build(ctx, *token, *month, nil)
		if err != nil {
			return fmt.Errorf("данные биржи: %w", err)
		}
		for _, r := range buy {
			extraBuy = append(extraBuy, report.ExtraRow{Date: r.Date, Name: r.Name, Resident: r.Resident,
				VAType: r.VAType, Rate: r.Rate, Rub: r.Rub, USDT: r.USDT})
		}
		for _, r := range sell {
			extraSale = append(extraSale, report.ExtraRow{Date: r.Date, Name: r.Name, Resident: r.Resident,
				VAType: r.VAType, Rate: r.Rate, Rub: r.Rub, USDT: r.USDT})
		}
		fmt.Printf("Биржа: покупок (₽→ВА) — %d, продаж (ВА→₽) — %d\n", len(extraBuy), len(extraSale))
	}
	opts := &report.FNOptions{
		Month: *month, Deals: reportable, Buybacks: buybacks, Companies: companies,
		Settings: settings, FlatRate: util.ToFloat(settings["kgs_rate"]),
		Rates: rates.Rub, USDRates: rates.Usd,
		ExtraBuy: extraBuy, ExtraSale: extraSale,
	}
	if err := report.BuildFNReportEtalon(path, opts); err != nil {
		return err
	}
	fmt.Printf("XLSX: %s (сделок: %d, откупок: %d, курсы НБКР: %s)\n",
		path, len(reportable), len(buybacks), rates.Source)
	if *doPDF {
		conv := pdf.New(cfg.LibreOfficePath, 1)
		pdfPath, err := conv.Convert(ctx, path)
		if err != nil {
			return fmt.Errorf("PDF: %w", err)
		}
		fmt.Printf("PDF:  %s\n", pdfPath)
	}
	return nil
}

// ─── Курсы НБКР ──────────────────────────────────────────────────────────────

// runRatesFetch — догружает курсы НБКР за месяц в базу (недостающие дни).
func runRatesFetch(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("rates-fetch", flag.ExitOnError)
	_ = fs.Parse(args)
	month := fs.Arg(0)
	if month == "" {
		return fmt.Errorf("укажите месяц: hodler-bot rates-fetch 2026-11")
	}
	if _, err := time.Parse("2006-01", month); err != nil {
		return fmt.Errorf("месяц в формате YYYY-MM, например 2026-11")
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	res, err := nbkr.EnsureMonthRates(ctx, st, month)
	if err != nil {
		return err
	}
	fmt.Printf("Курсы за %s: RUB — %d дн., USD — %d дн. (источник: %s)\n",
		month, len(res.Rub), len(res.Usd), res.Source)
	return nil
}

// ─── Закрытие сделок «ждёт акта» ────────────────────────────────────────────

// backupName — уникальное имя резервной копии (VACUUM INTO не перезаписывает файл).
func backupName(cfg *config.Config, prefix string) string {
	return fmt.Sprintf("%s.%s-%s", cfg.DBPath, prefix,
		time.Now().Format("20060102-150405.000000"))
}

// runCloseDeals — закрывает сделки, у которых оплата и USDT проставлены,
// а акта нет: ставит дату акта = дате сделки (сделка уходит из «В работе»
// и попадает в отчёт ФН). -month ограничивает месяцем, -dry-run — показать.
func runCloseDeals(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("close-deals", flag.ExitOnError)
	month := fs.String("month", "", "месяц YYYY-MM (пусто — все месяцы)")
	dry := fs.Bool("dry-run", false, "только показать, что будет закрыто")
	yes := fs.Bool("yes", false, "подтвердить закрытие")
	force := fs.Bool("force", false, "закрыть ВСЕ сделки без акта (даже без этапов оплаты/USDT)")
	_ = fs.Parse(args)
	if *month != "" {
		if _, err := time.Parse("2006-01", *month); err != nil {
			return fmt.Errorf("месяц в формате YYYY-MM, например 2026-11")
		}
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	var deals []*storage.Deal
	var err error
	if *force {
		deals, err = st.AllWithoutAct(ctx, *month)
	} else {
		deals, err = importer.AwaitingActDeals(ctx, st, *month)
	}
	if err != nil {
		return err
	}
	if len(deals) == 0 {
		fmt.Println("Сделок без акта нет — всё закрыто.")
		return nil
	}
	mode := "«ждёт акта» (оплата и USDT отмечены)"
	if *force {
		mode = "все без акта"
	}
	fmt.Printf("Сделок %s: %d%s\n", mode, len(deals), monthSuffix(*month))
	for _, d := range deals {
		fmt.Printf("  №%s · %s · %s · %s\n", d.DealNumber, d.DealDate, d.ClientName, util.RUAmount(d.FiatAmount)+" ₽")
	}
	if *dry {
		fmt.Printf("DRY-RUN: закроется %d сделок (дата акта = дата сделки)\n", len(deals))
		return nil
	}
	if !*yes {
		fmt.Println("Чтобы закрыть, повторите с флагом -yes (перед изменением будет резервная копия БД).")
		return nil
	}
	backup := backupName(cfg, "before-close")
	if err := st.BackupTo(ctx, backup); err != nil {
		return fmt.Errorf("резервная копия: %w", err)
	}
	fmt.Println("Резервная копия:", backup)
	var n int64
	if *force {
		n, err = st.CloseAllWithoutAct(ctx, *month)
	} else {
		var k int
		k, err = importer.CloseAwaitingAct(ctx, st, *month, false)
		n = int64(k)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Закрыто сделок: %d. Они уходят из «В работе» и попадают в отчёт ФН.\n", n)
	return nil
}

func monthSuffix(month string) string {
	if month == "" {
		return ""
	}
	return " за " + month
}

// ─── Импорт исторических сделок ──────────────────────────────────────────────

// runImportDeals — заводит исторические сделки продажи (сделанные до запуска бота)
// из CSV: Дата;Клиент;ИНН;USDT;RUB;Курс;Хэш;Заметка. Сделки создаются завершёнными.
func runImportDeals(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("import-deals", flag.ExitOnError)
	dry := fs.Bool("dry-run", false, "только показать, что будет добавлено")
	_ = fs.Parse(args)
	if fs.Arg(0) == "" {
		return fmt.Errorf("укажите CSV: hodler-bot import-deals сделки.csv")
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	res, err := importer.ImportDeals(ctx, st, fs.Arg(0), *dry)
	if err != nil {
		return err
	}
	if *dry {
		fmt.Printf("DRY-RUN: будет добавлено сделок — %d, уже есть — %d (новых клиентов: %d)\n",
			res.Added, res.Skipped, res.CompaniesCreated)
	} else {
		fmt.Printf("Добавлено сделок — %d, уже было — %d (новых клиентов: %d)\n",
			res.Added, res.Skipped, res.CompaniesCreated)
	}
	return nil
}

// ─── Откат закрытия сделок ───────────────────────────────────────────────────

// runUncloseDeals — откатывает принудительное закрытие: снимает акт у сделок,
// где оплата или USDT не отмечены (сделки возвращаются в «В работе»).
func runUncloseDeals(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("unclose-deals", flag.ExitOnError)
	month := fs.String("month", "", "месяц YYYY-MM (пусто — все месяцы)")
	dry := fs.Bool("dry-run", false, "только показать, что будет открыто")
	yes := fs.Bool("yes", false, "подтвердить откат")
	imported := fs.Bool("import", false, "откатить и этапы, проставленные импортом журнала (оплата/USDT/акт)")
	_ = fs.Parse(args)
	if *month != "" {
		if _, err := time.Parse("2006-01", *month); err != nil {
			return fmt.Errorf("месяц в формате YYYY-MM, например 2026-11")
		}
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	var deals []*storage.Deal
	var err error
	kinds := "закрытых без этапов оплаты/USDT"
	if *imported {
		deals, err = st.DealsWithImportedStages(ctx, *month)
		kinds = "с этапами, проставленными импортом журнала"
	} else {
		deals, err = st.DealsClosedWithoutStages(ctx, *month)
	}
	if err != nil {
		return err
	}
	if len(deals) == 0 {
		fmt.Printf("Сделок %s нет — откатывать нечего.\n", kinds)
		return nil
	}
	fmt.Printf("Сделок %s: %d%s\n", kinds, len(deals), monthSuffix(*month))
	for _, d := range deals {
		fmt.Printf("  №%s · %s · %s · %s\n", d.DealNumber, d.DealDate, d.ClientName, util.RUAmount(d.FiatAmount)+" ₽")
	}
	if *dry {
		fmt.Printf("DRY-RUN: будет откачено %d сделок\n", len(deals))
		return nil
	}
	if !*yes {
		fmt.Println("Чтобы откатить, повторите с флагом -yes (перед изменением будет резервная копия БД).")
		return nil
	}
	backup := backupName(cfg, "before-unclose")
	if err := st.BackupTo(ctx, backup); err != nil {
		return fmt.Errorf("резервная копия: %w", err)
	}
	fmt.Println("Резервная копия:", backup)
	var n int64
	if *imported {
		n, err = st.ReopenImportedStages(ctx, *month)
	} else {
		n, err = st.ReopenDealsClosedWithoutStages(ctx, *month)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Откачено сделок: %d. Они снова в «В работе» на своём этапе.\n", n)
	return nil
}

// ─── Сделки без хэшей ────────────────────────────────────────────────────────

// runDealsNoHash — печатает сделки без хэша транзакции (CSV в stdout):
// Номер;Дата;Клиент;Кошелёк клиента;USDT;RUB — чтобы найти переводы в блокчейне.
func runDealsNoHash(ctx context.Context, cfg *config.Config, st *storage.Store, args []string) error {
	fs := flag.NewFlagSet("deals-no-hash", flag.ExitOnError)
	month := fs.String("month", "", "месяц YYYY-MM (пусто — все)")
	_ = fs.Parse(args)
	if *month != "" {
		if _, err := time.Parse("2006-01", *month); err != nil {
			return fmt.Errorf("месяц в формате YYYY-MM, например 2026-11")
		}
	}
	if _, err := st.Migrate(ctx, cfg.BackupBeforeMigrate); err != nil {
		return err
	}
	deals, err := st.DealsForMonth(ctx, *month)
	if *month == "" {
		deals, err = st.RecentDeals(ctx, 1000, 0)
	}
	if err != nil {
		return err
	}
	fmt.Println("Номер;Дата;Клиент;Кошелёк клиента;USDT;RUB")
	n := 0
	for _, d := range deals {
		if d.Cancelled() || d.ActType != "sell" {
			continue
		}
		txs := storage.ParseTxs(d.Transactions)
		has := false
		for _, t := range txs {
			if strings.TrimSpace(t.TxHash) != "" && t.TxHash != "-" {
				has = true
				break
			}
		}
		if has {
			continue
		}
		n++
		fmt.Printf("%s;%s;%s;%s;%s;%s\n", d.DealNumber, d.DealDate, d.ClientName, d.ClientWallet,
			util.Num(d.VAAmount), util.Num(d.FiatAmount))
	}
	fmt.Printf("\nвсего без хэша: %d\n", n)
	return nil
}

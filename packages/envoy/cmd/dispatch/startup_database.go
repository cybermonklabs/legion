package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/poolguard"
)

func openConfiguredStore(ctx context.Context, boot bootConfig, extra ...store.OpenOption) (*store.Store, error) {
	opts := make([]store.OpenOption, 0, 4+len(extra))
	opts = append(opts, store.WithRoles(boot.Roles), store.WithPoolSizes(boot.PoolSizes))
	opts = append(opts, boot.poolOptions()...)
	return store.Open(ctx, boot.DatabaseURL, append(opts, extra...)...)
}

func openServerStore(ctx context.Context, boot bootConfig, leaseCallers *store.LeaseCallers, idleSessionEnded func(store.EndedSession), extra ...store.OpenOption) (*store.Store, error) {
	database, err := openConfiguredStore(ctx, boot, append(append(boot.storeOptions(), extra...), store.WithLeaseCallers(leaseCallers), store.WithDecorator(asof.Decorate),
		store.WithIdleSessionEnded(idleSessionEnded), store.WithIdentity(uuid.New()), store.WithSystemPart())...)
	if err != nil {
		return nil, err
	}
	database.FileSearch = boot.FileSearch
	boot.afterPoolOpen(database.Pool)
	return database, nil
}

const requestsRunAsOwnerLine = "dispatch: requests run as the tables' owner until this server starts again: repair what the error names, then restart it"

func openRequestStore(ctx context.Context, database *store.Store) (*store.Store, error) {
	requests, refused := store.OpenRequestStore(ctx, database)
	if !errors.Is(refused, store.ErrRequestRolesUnusable) {
		return requests, refused
	}
	var mayHide bool
	if err := database.Pool.QueryRow(ctx, `select `+store.MayHideSQL).Scan(&mayHide); err != nil {
		return nil, fmt.Errorf("%w; and the read whether the row policies may hide a row failed: %w", refused, err)
	}
	if mayHide {
		return nil, refused
	}
	slog.Warn(requestsRunAsOwnerLine, "error", refused)
	return database, nil
}

func (startup *startupState) openDatabase() {
	ctx, boot, appCfg := startup.ctx, startup.boot, startup.appCfg
	advisorystore.Instrument(startup.met)
	webDistDir, err := defaultWebDistDir(boot.WebDist)
	if err != nil {
		slog.Error("dispatch: resolve web dist dir", "error", err)
		startup.exitBoot()
	}
	release, dashboardEntry, err := readinessBuildForDist(boot, webDistDir)
	if err != nil {
		slog.Error("dispatch: identify release prerequisites", "error", err)
		startup.exitBoot()
	}

	idleSessionEnded := registerIdleSessionMetric(startup.met, slog.Default())
	acquireWaits := store.WithAcquireWaits(startup.met)
	database := openStepDatabase(ctx, boot, startup.leaseCallers, idleSessionEnded, acquireWaits)
	if database == nil {
		startup.exitBoot()
	}
	startIndexBuildOverdueCheck(ctx, &startup.runner, database, boot, startup.gate.prerequisites)
	go startup.gate.poll(ctx, database.Pool, release)
	select {
	case <-startup.gate.prerequisites:
	case <-ctx.Done():
		startup.exitBoot()
	}
	if err := database.DecideSearchRanking(ctx); err != nil {
		slog.Error("dispatch: decide how keyword search ranks", "error", err)
		startup.exitBoot()
	}
	if err := events.RaiseIDs(ctx, database.Pool); err != nil {
		slog.Error("dispatch: raise event ids", "error", err)
		startup.exitBoot()
	}
	ranking, err := database.SearchRanking(ctx, database.Pool)
	if err != nil {
		slog.Error("dispatch: read how keyword search ranks", "error", err)
		startup.exitBoot()
	}
	logSearchRanking(ranking)
	requests, err := openRequestStore(ctx, database)
	if err != nil {
		slog.Error("dispatch: open the request pool; refusing to start", "error", err)
		startup.exitBoot()
	}
	if err := store.CheckTextTreesPartitioned(ctx, database.Pool); err != nil {
		slog.Error("dispatch: text_trees is not partitioned; refusing to start", "error", err)
		startup.exitBoot()
	}
	if err := texttreefill.RecordBuild(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: record the display tree build", "error", err)
		startup.exitBoot()
	}
	logExtensionVersions(ctx, database.Pool, slog.Default(), "pg_textsearch")

	applyStagedSetting(boot)
	pmdoc.CreateHeldPlanFields(boot.CreateHeldPlanFields)
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		slog.Error("dispatch: install the block schema from the store", "error", err)
		startup.exitBoot()
	}

	mergeWindow := boot.MergeWindowRepos
	if (appCfg == nil || appCfg.PEM == "") && boot.ResultsGitHubTokenSource == nil {
		mergeWindow = nil
	}
	if err := delivery.ConfigureTaskReadinessRepositories(ctx, database.Pool, mergeWindow); err != nil {
		slog.Error("dispatch: record the repositories GitHub readiness watches", "error", err)
		startup.exitBoot()
	}
	attributor := delivery.NewAttributor().WithMergeWindow(mergeWindow).
		WithMergeBotClaims(mergeBotRepositories(boot.MergeBotModes, mergeWindow))

	if startup.runner.allows(jobRecipientsCatchUp) {
		pass, err := database.CatchUpRecipients(poolguard.WithTransactionTracking(ctx), model.PersonWordsEventTypesSQL)
		if err != nil {
			slog.Error("dispatch: catch up the recipients of the events an older build published", "error", err)
			startup.exitBoot()
		}
		slog.Info("dispatch: caught up the recipients of the events an older build published",
			"events", pass.Read, "rows", pass.Written, "bound", pass.Bound, "cursor_waits", pass.Hidden)
	}

	fileStore, err := openFileStore(ctx, boot)
	if err != nil {
		slog.Error("dispatch: configure the file store", "error", err)
		startup.exitBoot()
	}
	if fileStore != nil {
		slog.Info("dispatch: storing uploaded files in a bucket", "bucket", boot.FileStoreBucket)
	}
	startup.database, startup.requests = database, requests
	startup.mergeWindow = mergeWindow
	startup.attributor = attributor
	startup.webDistDir = webDistDir
	startup.release = release
	startup.dashboardEntry = dashboardEntry
	startup.fileStore = fileStore
}

func startIndexBuildOverdueCheck(ctx context.Context, runner *jobRunner, database *store.Store, boot bootConfig, prerequisites <-chan struct{}) {
	runner.startJob(jobIndexBuildOverdueCheck, func() {
		platform.RunIndexBuildOverdueCheck(ctx, database, prerequisites, cmp.Or(boot.IndexBuildOverdueEvery, platform.IndexBuildOverdueEvery),
			cmp.Or(boot.IndexBuildOverdue, platform.IndexBuildOverdueAfter))
	})
}

const recipientsCatchUpInterval = 5 * time.Second

func runRecipientsCatchUp(ctx context.Context, db *store.Store) {
	ticks := time.NewTicker(recipientsCatchUpInterval)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
		}
		pass, err := db.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn("dispatch: a tick of the recipients' catch-up pass failed", "error", err)
			}
		case pass.Written > 0 || pass.Hidden:
			slog.Info("dispatch: a tick of the recipients' catch-up pass wrote rows or waits on a hidden start",
				"events", pass.Read, "rows", pass.Written, "cursor_waits", pass.Hidden)
		}
	}
}

func defaultWebDistDir(configured string) (string, error) {
	if configured != "" {
		return filepath.Abs(configured)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	for i := 0; i < 6; i++ {
		candidate := filepath.Join(dir, "packages", "dispatch", "web", "dist")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	candidate := filepath.Join(filepath.Dir(exe), "..", "..", "dispatch", "web", "dist")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		abs, _ := filepath.Abs(candidate)
		return abs, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, "packages", "dispatch", "web", "dist"), nil
}

const searchFillDeferredLine = "dispatch: the keyword fill is deferred; this process fills no keyword table"

var searchFillTables = [...]string{"search_text_versions", "search_text_versions_fill"}

type searchFillReadBounds struct{ lock, statement, client time.Duration }

const (
	searchFillTableLockTimeout     = 5 * time.Second
	searchFillTableStatementMargin = time.Second
	searchFillTableClientMargin    = 4 * time.Second
)

func searchFillBounds(lock time.Duration) searchFillReadBounds {
	lock = cmp.Or(lock, searchFillTableLockTimeout)
	statement := lock + searchFillTableStatementMargin
	return searchFillReadBounds{lock: lock, statement: statement, client: statement + searchFillTableClientMargin}
}

func searchFillTableRows(ctx context.Context, pool *store.Pool, clk bootClock, bounds searchFillReadBounds) []any {
	fields := make([]any, 0, 4*len(searchFillTables))
	for _, table := range searchFillTables {
		key := table + "_rows"
		holdsRow, err := searchFillTableHoldsRow(ctx, pool, clk, table, bounds)
		switch {
		case err != nil:
			fields = append(fields, key, "unknown", key+"_error", err.Error())
		case holdsRow:
			fields = append(fields, key, "some")
		default:
			fields = append(fields, key, "none")
		}
	}
	return fields
}

func searchFillTableHoldsRow(ctx context.Context, pool *store.Pool, clk bootClock, table string, bounds searchFillReadBounds) (bool, error) {
	ctx, cancel := clk.WithTimeout(ctx, bounds.client)
	defer cancel()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`,
		fmt.Sprintf("%dms", bounds.lock.Milliseconds()),
		fmt.Sprintf("%dms", bounds.statement.Milliseconds())); err != nil {
		return false, err
	}
	var holdsRow bool
	err = tx.QueryRow(ctx, "select exists(select 1 from public."+table+")").Scan(&holdsRow)
	return holdsRow, err
}

func openFileStore(ctx context.Context, boot bootConfig) (files.Store, error) {
	if boot.FileStoreBucket == "" {
		return nil, nil
	}
	return files.Open(ctx, boot.FileStoreBucket)
}

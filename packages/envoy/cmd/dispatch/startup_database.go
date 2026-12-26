package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/poolguard"
)

func openServerStore(ctx context.Context, boot bootConfig, extra ...store.OpenOption) (*store.Store, error) {
	var opts []store.OpenOption
	if boot.PoolBudget > 0 {
		opts = append(opts, store.WithPoolBudget(boot.PoolBudget))
	}
	if boot.PoolIdle > 0 {
		opts = append(opts, store.WithMaxConnIdleTime(boot.PoolIdle))
	}
	opts = append(opts, extra...)
	database, err := store.Open(ctx, boot.DatabaseURL, opts...)
	if err != nil {
		return nil, err
	}
	if boot.PoolBudget > 0 {
		sizes := database.Pool.Sizes()
		slog.Info("dispatch: pools scaled to the test connection budget", "budget", boot.PoolBudget,
			"shared", sizes.Shared, "rooms", sizes.Rooms, "room_appends", sizes.RoomAppends, "leases", sizes.Leases,
			"outbox", sizes.Outbox, "compaction", sizes.Compaction, "text_trees", sizes.TextTrees, "horizon", sizes.Horizon)
	}
	return database, nil
}

// giveWayOption is the give-way every lock watch runs on a store this binary opens to migrate or to
// serve: a migration and the server's own index builds and drops each cancel a blocker that holds
// the index upkeep's key (indexupkeep.KeyNamespace, key 0) and names itself a maintenance backend
// (store.MaintenanceApplicationPrefix), and tell gave. The step-off boot's store (openStore), the
// step-on boot's (openStepStore), envoy-dispatch migrate's (openReleaseStore) and a DB
// subcommand's (openMigratedWithoutBlockSchema) all take it.
func giveWayOption(gave *indexupkeep.GiveWays) store.OpenOption {
	return store.WithGiveWay(pgmigrate.GiveWay{
		Namespace: indexupkeep.KeyNamespace, Key: 0,
		ApplicationPrefix: store.MaintenanceApplicationPrefix,
		Gave:              gave.Gave,
	})
}

// openStore opens a step-off boot's store (openServerStore) with the give-way (giveWayOption), which
// tells startup.giveWays.
func (startup *startupState) openStore() (*store.Store, error) {
	return openServerStore(startup.ctx, startup.boot, giveWayOption(&startup.giveWays))
}

// openStepStore opens a step-on boot's store (openStepDatabase) with the same give-way, so the
// server's own index builds and drops cancel a maintenance statement as a step-off boot's do. It
// answers nil where the boot's context ended first.
func (startup *startupState) openStepStore() *store.Store {
	return openStepDatabase(startup.ctx, startup.boot, giveWayOption(&startup.giveWays))
}

func (startup *startupState) openDatabase() {
	ctx, boot, appCfg := startup.ctx, startup.boot, startup.appCfg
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

	var database *store.Store
	if boot.MigrateStep {
		database = startup.openStepStore()
		if database == nil {
			startup.exitBoot()
		}
		go startup.gate.poll(ctx, database.Pool, release)
		select {
		case <-startup.gate.prerequisites:
		case <-ctx.Done():
			startup.exitBoot()
		}
	} else {
		database, err = startup.openStore()
		if err != nil {
			slog.Error("dispatch: open database", "error", err)
			os.Exit(1)
		}
		if err := database.MigrateForServing(ctx); err != nil {
			slog.Error("dispatch: migrate database", "error", explainMigrateError(err))
			os.Exit(1)
		}
	}
	// A give-way the migrations' lock watch heard was logged at once; it is recorded now, against
	// the record the migrations have made sure of, and every later one as it is heard. A step-on
	// process binds once its gate has read this release's migrations applied.
	startup.giveWays.Bind(database)
	if err := store.CheckTextTreesPartitioned(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: text_trees is not partitioned; refusing to start", "error", err)
		fmt.Fprintln(os.Stderr, err)
		startup.exitBoot()
	}
	if err := texttreefill.RecordBuild(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: record the display tree build", "error", err)
		startup.exitBoot()
	}
	if !boot.MigrateStep {
		if err := ensureTextTreePartitionAtBoot(ctx, database.Pool, pmdoc.DisplayTreeVersionNow(), textTreePartitionBootWindow); err != nil {
			slog.Error(textTreePartitionBootFailedLine, "error", err, "version", pmdoc.DisplayTreeVersionNow())
		}
	}
	logExtensionVersions(ctx, database.Pool, slog.Default(), "pg_textsearch")
	var searchIndexesInBackground bool
	if !boot.MigrateStep {
		searchIndexesInBackground = buildSearchIndexesAtBoot(ctx, database, boot.SearchIndexBackground)
	}

	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn(createStagedLine, "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		slog.Error("dispatch: install the block schema from the store", "error", err)
		startup.exitBoot()
	}

	if moved, err := delivery.DrainPending(ctx, database.Pool); err != nil {
		slog.Warn("dispatch: move the delivery changes left pending into the change log; the hub's and the facts consumer's drains move them", "error", err)
	} else if moved > 0 {
		slog.Info("dispatch: moved the delivery changes left pending into the change log", "moved", moved)
	}

	mergeWindow, approvalCheck := boot.MergeWindowRepos, boot.MergeWindowApprovalCheck
	if appCfg == nil || appCfg.PEM == "" {
		mergeWindow, approvalCheck = nil, mergewindow.ApprovalCheck{}
	}
	mergeableReadSince, err := mergeBotReadSince(ctx, database.Pool, mergeWindow, boot.MergeBotModes)
	if err != nil {
		slog.Error("dispatch: read the mergeability process-start barrier", "error", err)
		startup.exitBoot()
	}
	attributor := delivery.NewAttributor().WithMergeWindow(mergeWindow).WithApprovalCheck(approvalCheck).
		WithMergeableReadSince(mergeableReadSince).WithMergeBotClaims(mergeBotRepositories(boot.MergeBotModes, mergeWindow))

	// kept for one release: decisions-step
	decisionStep := docs.NewDecisionStep(database, buildCommit, nil)
	releaseEnv := releasePassEnv{
		Database: database, Build: release.ReleaseBuild, HoldDecisionsStep: boot.HoldDecisionsStep,
		DecisionStep: decisionStep, WebDistDir: webDistDir, DashboardTimeout: dashboardPublishTimeout,
	}
	if !boot.MigrateStep {
		for _, pass := range [...]struct {
			index   int
			failure string
		}{
			{documentSearchReleasePass, "dispatch: fill document_search for the documents stored before this release"},
			{sessionTitlesReleasePass, "dispatch: fill session_titles for the events stored before this release"},
			{versionCountsReleasePass, "dispatch: fill artifact_version_counts for the artifacts stored before this release"},
			{taskRunStartsReleasePass, "dispatch: fill task run starts for stored document versions"},
			{issueSessionsReleasePass, "dispatch: fill issue_sessions for the events stored before this release"},
			{decisionsReleasePass, "dispatch: the decisions step's backfill"},
		} {
			if err := releasePasses[pass.index].run(ctx, releaseEnv); err != nil {
				slog.Error(pass.failure, "error", err)
				os.Exit(1)
			}
		}

		if outside, err := database.AsksOutsideAnchorArtifactIndex(ctx); err != nil {
			slog.Warn("dispatch: count the anchored asks left out of asks_anchor_artifact_id", "error", err)
		} else if outside > 0 {
			slog.Warn("dispatch: anchored asks left out of asks_anchor_artifact_id: their anchor's artifact_id is not a lower-case document id, so settlement records no mark for them", "count", outside)
		}
		if err := releasePasses[dashboardReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: publish dashboard assets", "error", err)
			os.Exit(1)
		}
	}

	fileStore, err := openFileStore(ctx, boot)
	if err != nil {
		slog.Error("dispatch: configure the file store", "error", err)
		startup.exitBoot()
	}
	if fileStore != nil {
		slog.Info("dispatch: storing uploaded files in a bucket", "bucket", boot.FileStoreBucket)
	}
	startup.database = database
	startup.mergeWindow = mergeWindow
	startup.approvalCheck = approvalCheck
	startup.mergeableReadSince = mergeableReadSince
	startup.attributor = attributor
	startup.webDistDir = webDistDir
	startup.release = release
	startup.dashboardEntry = dashboardEntry
	startup.releaseEnv = releaseEnv
	startup.fileStore = fileStore
	startup.searchIndexesInBackground = searchIndexesInBackground
	startup.decisionStep = decisionStep
}

const textTreePartitionBootWindow = time.Minute

const textTreePartitionBootPause = 250 * time.Millisecond

const textTreePartitionBootFailedLine = "dispatch: make the display tree partition of this build's version; the first store at it makes a missing one, and the display tree fill repairs a pending one"

func ensureTextTreePartitionAtBoot(ctx context.Context, pool *store.Pool, version int, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		err := store.EnsureTextTreePartition(ctx, pool, version)
		retry := store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || errors.Is(err, store.ErrTextTreePartitionRepairBusy)
		if err == nil || !retry || !time.Now().Before(deadline) {
			return err
		}
		pause := time.NewTimer(min(textTreePartitionBootPause, time.Until(deadline)))
		select {
		case <-ctx.Done():
			pause.Stop()
			return err
		case <-pause.C:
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

func explainMigrateError(err error) error {
	if err == nil {
		return nil
	}
	s := store.ReadSQLState(err)
	switch {
	case s.Is(pgerrcode.InsufficientPrivilege) && strings.Contains(s.PgError().Message, `extension "vector"`):
		return fmt.Errorf(
			"%w (this database's own migration role cannot CREATE EXTENSION; the deployment's bootstrap, "+
				"run as the cluster's master role, must install the vector extension before Dispatch boots "+
				"against this database for the first time - not something retrying the migration fixes)",
			err,
		)
	case s.Is(pgerrcode.FeatureNotSupported) && strings.Contains(s.PgError().Message, `extension "pg_textsearch"`),
		s.Is(pgerrcode.RaiseException) && strings.Contains(s.PgError().Message, "pg_textsearch library not loaded"):
		return fmt.Errorf(
			"%w (Dispatch's search needs the extension pg_textsearch: the database server must ship it and load it "+
				"in shared_preload_libraries, which takes a restart of the server; on Cloud SQL, set the database flag "+
				"cloudsql.enable_pg_textsearch to on - not something retrying the migration fixes)",
			err,
		)
	}
	return err
}

const dashboardPublishTimeout = 60 * time.Second

const createStagedLine = "dispatch: this test process creates the elements its block schema stages for the next version"

const searchFillDeferredLine = "dispatch: the keyword fill is deferred; this process fills no keyword table"

var searchFillTables = [...]string{"search_text_versions", "search_text_versions_fill"}

type searchFillReadBounds struct{ lock, statement, client time.Duration }

const (
	searchFillTableLockTimeout     = 5 * time.Second
	searchFillTableStatementMargin = time.Second
	searchFillTableClientMargin    = 4 * time.Second
)

const searchFillTableLockTimeoutFloor = time.Millisecond

func searchFillBounds(lock time.Duration) searchFillReadBounds {
	if lock <= 0 {
		lock = searchFillTableLockTimeout
	}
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

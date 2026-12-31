package main

import (
	"cmp"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/poolguard"
)

func storeOpenOptions(boot bootConfig) []store.OpenOption {
	opts := []store.OpenOption{store.WithIndexBuildBudget(cmp.Or(boot.SmallIndexBuildBudget, store.SmallIndexBuildBudget))}
	if boot.LargeTableBytes > 0 {
		opts = append(opts, store.WithLargeTableBytes(boot.LargeTableBytes))
	}
	if boot.ExtraMigrations != "" {
		opts = append(opts, store.WithExtraMigrations(os.DirFS(boot.ExtraMigrations)))
	}
	if len(boot.RetiredIndexes) > 0 {
		opts = append(opts, store.WithRetiredIndexes(boot.RetiredIndexes...))
	}
	return opts
}

func openConfiguredStore(ctx context.Context, boot bootConfig, extra ...store.OpenOption) (*store.Store, error) {
	opts := make([]store.OpenOption, 0, 4+len(extra))
	opts = append(opts, store.WithRoles(boot.Roles), store.WithPoolSizes(boot.PoolSizes))
	if boot.PoolBudget > 0 {
		opts = append(opts, store.WithPoolBudget(boot.PoolBudget))
	}
	if boot.PoolIdle > 0 {
		opts = append(opts, store.WithMaxConnIdleTime(boot.PoolIdle))
	}
	return store.Open(ctx, boot.DatabaseURL, append(opts, extra...)...)
}

func openServerStore(ctx context.Context, boot bootConfig, leaseCallers *store.LeaseCallers, idleSessionEnded func(store.EndedSession)) (*store.Store, error) {
	database, err := openConfiguredStore(ctx, boot, append(storeOpenOptions(boot), store.WithLeaseCallers(leaseCallers), store.WithDecorator(asof.Decorate),
		store.WithIdleSessionEnded(idleSessionEnded))...)
	if err != nil {
		return nil, err
	}
	database.FileSearch = boot.FileSearch
	if boot.PoolBudget > 0 {
		sizes := database.Pool.Sizes()
		slog.Info("dispatch: pools scaled to the test connection budget", "budget", boot.PoolBudget,
			"shared", sizes.Shared, "rooms", sizes.Rooms, "document_checks", sizes.DocumentChecks, "room_appends", sizes.RoomAppends, "leases", sizes.Leases,
			"outbox", sizes.Outbox, "compaction", sizes.Compaction, "text_trees", sizes.TextTrees, "horizon", sizes.Horizon)
	}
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
	var database *store.Store
	if boot.MigrateStep {
		database = openStepDatabase(ctx, boot, startup.leaseCallers, idleSessionEnded)
		if database == nil {
			startup.exitBoot()
		}
		startIndexBuildOverdueCheck(ctx, &startup.runner, database, boot)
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
	} else {
		database, err = openServerStore(ctx, boot, startup.leaseCallers, idleSessionEnded)
		if err != nil {
			slog.Error("dispatch: open database", "error", err)
			startup.exit(1)
		}
		if err := database.Migrate(ctx); err != nil {
			slog.Error("dispatch: migrate database", "error", explainMigrateError(err))
			startup.exit(1)
		}
		startIndexBuildOverdueCheck(ctx, &startup.runner, database, boot)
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
		searchIndexesInBackground = buildSearchIndexesAtBoot(ctx, database, &startup.runner, boot.SearchIndexBackground)
	}

	applyStagedSetting(boot)
	pmdoc.CreateHeldPlanFields(boot.CreateHeldPlanFields)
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
	if (appCfg == nil || appCfg.PEM == "") && boot.ResultsGitHubTokenSource == nil {
		mergeWindow, approvalCheck = nil, mergewindow.ApprovalCheck{}
	}
	if err := delivery.ConfigureTaskReadinessRepositories(ctx, database.Pool, mergeWindow); err != nil {
		slog.Error("dispatch: record the repositories GitHub readiness watches", "error", err)
		startup.exitBoot()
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
			{issueLastEventReleasePass, "dispatch: fill issue_last_event for the events stored before this release"},
			{versionCountsReleasePass, "dispatch: fill artifact_version_counts for the artifacts stored before this release"},
			{personAnswersReleasePass, "dispatch: fill person_answers for the answers and replies stored before this release"},
			{workflowStepOrderReleasePass, "dispatch: fill workflow step order for the runs stored before this release"},
			{workflowTaskAttemptKeysReleasePass, "dispatch: fill workflow task attempt keys for the attempts stored before this release"},
			{decisionsReleasePass, "dispatch: the decisions step's backfill"},
		} {
			if err := releasePasses[pass.index].run(ctx, releaseEnv); err != nil {
				slog.Error(pass.failure, "error", err)
				startup.exit(1)
			}
		}

		if outside, err := database.AsksOutsideAnchorArtifactIndex(ctx); err != nil {
			slog.Warn("dispatch: count the anchored asks left out of asks_anchor_artifact_id", "error", err)
		} else if outside > 0 {
			slog.Warn("dispatch: anchored asks left out of asks_anchor_artifact_id: their anchor's artifact_id is not a lower-case document id, so settlement records no mark for them", "count", outside)
		}
		if err := releasePasses[dashboardReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: publish dashboard assets", "error", err)
			startup.exit(1)
		}
	}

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

func startIndexBuildOverdueCheck(ctx context.Context, runner *jobRunner, database *store.Store, boot bootConfig) {
	runner.startJob(jobIndexBuildOverdueCheck, func() {
		api.RunIndexBuildOverdueCheck(ctx, database, cmp.Or(boot.IndexBuildOverdueEvery, api.IndexBuildOverdueEvery),
			cmp.Or(boot.IndexBuildOverdue, api.IndexBuildOverdueAfter))
	})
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
		if clock.Real().Sleep(ctx, min(textTreePartitionBootPause, time.Until(deadline))) != nil {
			return err
		}
	}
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
	case s.Is(pgerrcode.InsufficientPrivilege) && s.PgError().Message == "permission denied to create role":
		return fmt.Errorf(
			"%w (this database's own migration role cannot CREATE ROLE, and a role that the migration makes does not exist "+
				"yet: dispatch_reader, dispatch_app or dispatch_row_limited; the deployment's bootstrap, run as the cluster's "+
				"master role, must make all three before Dispatch boots - on AWS, apply the Dispatch component version whose "+
				"bootstrap makes them before moving the image to this release; not something retrying the migration fixes)",
			err,
		)
	case s.Is(pgerrcode.InsufficientPrivilege) && strings.HasPrefix(s.PgError().Message, "must be owner of database "):
		return fmt.Errorf(
			"%w (a migration sets a default of this database (ALTER DATABASE ... SET), which needs the database owner's rights, and "+
				"this database's own migration role is neither the owner nor a member of the owner's role with INHERIT; make the role "+
				"the database's owner, or grant it the owner's role with INHERIT TRUE, before Dispatch boots - not something retrying "+
				"the migration fixes)",
			err,
		)
	}
	return err
}

const dashboardPublishTimeout = 60 * time.Second

const searchFillDeferredLine = "dispatch: the keyword fill is deferred; this process fills no keyword table"

var searchFillTables = [...]string{"search_text_versions", "search_text_versions_fill"}

type searchFillReadBounds struct{ lock, statement, client time.Duration }

const (
	searchFillTableLockTimeout     = 5 * time.Second
	searchFillTableStatementMargin = time.Second
	searchFillTableClientMargin    = 4 * time.Second
)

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

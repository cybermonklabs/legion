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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/poolguard"
)

var leasePurpose = store.Purpose{Name: duty.LeasePoolName, Size: duty.LeasePoolSize, MinSize: duty.LeasePoolMinSize}

// listenPoolSize bounds the listener pool (listenPurpose). Five connections dial through it - the
// delivery hub's and the event stream relay's listeners, each held only while something subscribes
// to them, the events outbox's listener, the process's shared listener hub (pglisten.Hub, on which
// the document rooms' room sync and the woken background loops are registered, one connection for
// all of their channels) and the document rooms' NOTIFY sender - and a sixth, the test hooks'
// (api/test_hooks_fanout.go), under DISPATCH_TEST_HOOKS alone, which production never sets. Each
// connection is hijacked as soon as it is opened, so it leaves with its caller and the pool holds
// none between dials: what one bounds is dials in flight, not connections held. A caller
// redialling while another dials waits that dial out, which is what a loop that dials and then
// waits for notifications for the life of the process can afford, and what the sender's first send
// after a failure can afford too.
const listenPoolSize = 1

var listenPurpose = store.Purpose{Name: "listener", Size: listenPoolSize}

// listenerConnections is how many connections the listener pool (listenPurpose) dials and hands off
// at once in production: the events outbox's LISTEN (outbox/lease.go) and the document rooms' two (store.Dedicated) - the shared listener hub that
// room sync and the woken background loops are registered on, and the NOTIFY sender, which opens at
// the first send and then stays open - each held for the life of the process, and the delivery
// hub's and the event stream relay's, each held only while something subscribes to them. A process
// nobody streams from and no Delivery page is open on holds at most three of the five: the outbox's
// LISTEN, the shared listener hub's, and the sender's once it has sent; the count is what it may
// hold at once. The outbox's LISTEN is its own rather than a registration on the hub: the LISTEN
// starts and stops inside outbox.Outbox.Run, while the hub takes no registration once it runs. The
// test hooks' fan-out holds a sixth (testHooksListenerConnections), which production never sets, so
// it is not counted here. connectionsPerProcess counts these rather than listenPoolSize, since the
// pool holds none of them.
const listenerConnections = 5

// testHooksListenerConnections is the listener connection a process holds beyond
// listenerConnections under DISPATCH_TEST_HOOKS: the test hooks' fan-out
// (api/test_hooks_fanout.go). No deployment sets the hooks, so listenerConnections leaves it out; a
// connection budget is only ever a test process's, which runs with them, so a budget counts it
// (budgetFixed, testlimits.ConnectionsPerTestProcess).
const testHooksListenerConnections = 1

// healthPoolSize bounds the connections the health probe uses. The probe answers one question -
// is Postgres reachable, and at which schema - and asks it on a connection nothing else can take,
// so one is not a ration but the whole design.
const healthPoolSize = 1

var healthPurpose = store.Purpose{Name: "health probe", Size: healthPoolSize, ApplicationName: "dispatch-health"}

func newHealthProbe(base *store.Pool) *store.HealthProbe {
	return store.NewHealthProbe(base, healthPurpose)
}

var budgetedPools = []store.Purpose{
	store.SharedPurpose, docs.RoomsPurpose, docs.RoomAppendsPurpose, leasePurpose, outbox.PoolPurpose,
	outbox.RelayPurpose, docs.CompactionPurpose, texttreefill.PoolPurpose, events.HorizonPurpose,
	ratelimit.BulkGraphQLPurpose, ratelimit.TargetedGraphQLPurpose,
}

// budgetFixed is what a process given a connection budget opens outside budgetedPools, whatever its
// budget: the health probe's pool and retirement allowance (store.HealthRetirementAllowance), the
// registry's pool, the HNSW freeze's direct connection (hnswfreeze.Connections) and one connection
// per listener it may hold at once, the test hooks' included.
const budgetFixed = healthPoolSize + store.HealthRetirementAllowance + processes.RegistryPoolSize + hnswfreeze.Connections +
	listenerConnections + testHooksListenerConnections

func minBudget() int { return store.MinBudget(budgetFixed, budgetedPools...) }

func connectionsPerProcess() int {
	total := healthPoolSize + store.HealthRetirementAllowance + processes.RegistryPoolSize + hnswfreeze.Connections + listenerConnections
	for _, pool := range budgetedPools {
		total += int(pool.Size)
	}
	return total
}

func openServerStore(ctx context.Context, boot bootConfig, histories *store.HistoryGate, route *store.Route) (*store.Store, store.Budget, error) {
	opts := []store.OpenOption{store.WithDecorator(route.Decorate), asof.WithCutDecorator(histories)}
	var budget store.Budget
	if boot.PoolBudget > 0 {
		var err error
		budget, err = store.NewBudget(boot.PoolBudget, budgetFixed, budgetedPools...)
		if err != nil {
			return nil, store.Budget{}, err
		}
		opts = append(opts, store.WithBudget(budget))
	}
	if boot.PoolIdle > 0 {
		opts = append(opts, store.WithMaxConnIdleTime(boot.PoolIdle))
	}
	database, err := store.Open(ctx, boot.DatabaseURL, opts...)
	if err != nil {
		return nil, store.Budget{}, err
	}
	if boot.PoolBudget > 0 {
		fields := []any{"budget", boot.PoolBudget}
		for _, pool := range budgetedPools {
			fields = append(fields, strings.ReplaceAll(pool.Name, " ", "_"), budget.Of(pool).Size)
		}
		slog.Info("dispatch: pools scaled to the test connection budget", fields...)
	}
	return database, budget, nil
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

	startup.histories = store.NewHistoryGate()
	startup.relayRoute = outbox.NewRelayRoute()
	var database *store.Store
	var budget store.Budget
	if boot.MigrateStep {
		database, budget = openStepDatabase(ctx, boot, startup.histories, startup.relayRoute)
		if database == nil {
			startup.exitBoot()
		}
		startup.health = newHealthProbe(database.Pool)
		go startup.gate.poll(ctx, database.Pool, startup.health, release)
		select {
		case <-startup.gate.prerequisites:
		case <-ctx.Done():
			startup.exitBoot()
		}
	} else {
		database, budget, err = openServerStore(ctx, boot, startup.histories, startup.relayRoute)
		if err != nil {
			slog.Error("dispatch: open database", "error", err)
			os.Exit(1)
		}
		startup.health = newHealthProbe(database.Pool)
		if err := database.MigrateForServing(ctx); err != nil {
			slog.Error("dispatch: migrate database", "error", explainMigrateError(err))
			os.Exit(1)
		}
	}
	if err := store.CheckTextTreesPartitioned(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: text_trees is not partitioned; refusing to start", "error", err)
		fmt.Fprintln(os.Stderr, err)
		startup.exitBoot()
	}
	startup.budget = budget
	startup.listen = store.NewPurposePool(database.Pool, listenPurpose)
	startup.horizon = store.NewPurposePool(database.Pool, budget.Of(events.HorizonPurpose))
	startup.leasePool = store.NewPurposePool(database.Pool, budget.Of(leasePurpose))
	startup.textTrees = store.NewPurposePool(database.Pool, budget.Of(texttreefill.PoolPurpose))
	startup.githubLanes = ratelimit.NewGraphQLLanes(database.Pool, budget)
	listen := startup.listen
	startup.listenDial = func(ctx context.Context) (*pgx.Conn, error) {
		return store.Hijack(ctx, database.Pool, listen)
	}
	if err := texttreefill.RecordBuild(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: record the display tree build", "error", err)
		startup.exitBoot()
	}
	if !boot.MigrateStep {
		if err := ensureTextTreePartitionAtBoot(ctx, database, pmdoc.DisplayTreeVersionNow(), textTreePartitionBootWindow); err != nil {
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

func ensureTextTreePartitionAtBoot(ctx context.Context, database *store.Store, version int, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		err := store.EnsureTextTreePartition(ctx, database.Pool, database.TextTreeVersions(), version)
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

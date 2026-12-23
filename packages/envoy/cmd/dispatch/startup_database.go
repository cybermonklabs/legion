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

// leasePurpose is the lease pool (duty.LeasePoolName), which the server hands out only as
// reservations (store.NewLeaseCallers): duty sizes it and argues its floor, and the server
// declares it, since store imports duty and so duty declares no store.Purpose.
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

// listenPurpose is the listener pool, the one pool every LISTEN and dedicated connection of the
// process is dialled from (store.Hijack, store.Dedicated). The process declares it once, hands it
// to the API (api.Deps.Listen) and a dial of it to the events outbox, the shared listener hub and
// the document service's sender (docs.Deps.Dedicated), and closes it with the process.
var listenPurpose = store.Purpose{Name: "listener", Size: listenPoolSize}

// listenerConnections is how many connections the listener pool (listenPurpose) dials and hands off
// at once in production: the events outbox's LISTEN on dispatch_events and dispatch_duty_holds
// (outbox/lease.go) and the document rooms' two (store.Dedicated) - the shared listener hub that
// room sync and the woken background loops are registered on, and the NOTIFY sender, which opens at
// the first send and then stays open - each held for the life of the process, and the delivery
// hub's and the event stream relay's, each held only while something subscribes to them. A process
// nobody streams from and no Delivery page is open on holds at most three of the five: the outbox's
// LISTEN where it runs with NATS, the shared listener hub's, and the sender's once it has sent; the
// count is what it may hold at once. The outbox's LISTEN is its own rather than a registration on
// the hub: the process builds the outbox only with NATS, and the LISTEN starts and stops inside
// outbox.Outbox.Run, while the hub takes no registration once it runs. The test hooks' fan-out
// holds a sixth (testHooksListenerConnections), which production never sets, so it is not counted
// here. connectionsPerProcess counts these rather than listenPoolSize, since the pool holds none of
// them.
const listenerConnections = 5

// testHooksListenerConnections is the listener connection a process holds beyond
// listenerConnections under DISPATCH_TEST_HOOKS: the test hooks' fan-out (api/test_hooks_fanout.go).
// No deployment sets the hooks, so listenerConnections leaves it out; a connection budget is only
// ever a test process's, which runs with them, so a budget counts it (budgetFixed,
// testlimits.ConnectionsPerTestProcess).
const testHooksListenerConnections = 1

// healthPoolSize bounds the connections the health probe uses (healthPurpose). The probe answers
// one question - is Postgres reachable, and at which schema - and asks it on a connection nothing
// else can take, so one is not a ration but the whole design.
const healthPoolSize = 1

// healthPurpose is the health probe's pool (store.HealthProbe), which /healthz, /readyz, the boot's
// probe before this process joins the registry and shutdown's probes read through. The server
// declares one per process and closes it last, once the shared pool has closed, so the probe
// answers for as long as that close waits. Its connections name themselves dispatch-health in
// pg_stat_activity, so a reader of the database's sessions, and a test's proxy that holds the
// probe by name, tells the probe from a request. It sends no ping when a connection is taken
// (store.NewHealthProbe): each probe runs its own statement at once and retires a connection that
// failed it itself (store.HealthProbe), where a ping that failed inside Acquire would be destroyed
// by pgxpool with no caller able to close its socket.
var healthPurpose = store.Purpose{Name: "health probe", Size: healthPoolSize, ApplicationName: "dispatch-health"}

// newHealthProbe is the health probe over a health pool beside base (healthPurpose), opening
// nothing: the pool opens at the probe's first read.
func newHealthProbe(base *store.Pool) *store.HealthProbe {
	return store.NewHealthProbe(base, healthPurpose)
}

// budgetedPools are the pools of a serving process that a test process's connection budget scales
// (store.NewBudget), at production's sizes: the shared pool and every purpose pool but the health
// probe's and the listener pool, whose connections no budget scales (budgetFixed). Their order
// breaks NewBudget's ties for a connection the rounding leaves: of two pools that give up as much,
// the one listed first takes it, the bulk GraphQL lane before the targeted one.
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

// minBudget is the fewest connections DISPATCH_TEST_POOL_BUDGET may give a test process: every
// budgeted pool at its floor (store.Purpose.MinSize), beside budgetFixed.
func minBudget() int { return store.MinBudget(budgetFixed, budgetedPools...) }

// connectionsPerProcess is the most Postgres backends one serving process opens at production's
// sizes, which every deployment runs: every budgeted pool's size, the health probe's pool and its
// retirement allowance (a retiring health backend overlapping its replacement), the registry's
// pool, the HNSW freeze's direct connection, and one connection per listener the process may hold
// at once in production (listenerConnections), which the listener pool dials and hands off rather
// than holds. Transient PostgreSQL cancel sockets are not server backends and are outside it. It is
// the one sum of the server's pools: testlimits.ConnectionsPerProcess, which the test suites and
// envoy-infra read and which this binary may not import, states it, and
// TestDeclaredPurposePoolsSumToConnectionsPerProcess holds the two equal. During a roll, every pod
// that holds connections times this must fit in the database's max_connections less its reserve
// (store.SharedPoolSize says how to check it).
func connectionsPerProcess() int {
	total := healthPoolSize + store.HealthRetirementAllowance + processes.RegistryPoolSize + hnswfreeze.Connections + listenerConnections
	for _, pool := range budgetedPools {
		total += int(pool.Size)
	}
	return total
}

// openServerStore opens the server's database (store.Open) under the cut decorator, so every
// handler and every callee it hands this store's pool to (the API, the document service, the
// session answers, the display trees) reads at a request's cut through it (asof.Decorate), with
// histories, the history fills this process has read done, and under route beneath it, which sends
// a relay's calls to the delivery relay's pool once the boot serves one (outbox.NewRelayRoute); a
// nil route sends every call to the shared pool. The subcommands' stores serve no request and open
// undecorated. It applies any test-only pool options
// boot carries: DISPATCH_TEST_POOL_BUDGET (store.WithBudget), whose scaled pool sizes it logs so a
// test can read them and answers for the pools the process declares (store.Budget.Of), and
// DISPATCH_TEST_POOL_IDLE (store.WithMaxConnIdleTime). When neither is set it answers the zero
// Budget and keeps production's pool sizes and DATABASE_URL's idle time and health-check period,
// else pgxpool's 30m and 1m.
func openServerStore(ctx context.Context, boot bootConfig, histories *store.HistoryGate, route *store.Route) (*store.Store, store.Budget, error) {
	var opts []store.OpenOption
	if route != nil {
		opts = append(opts, store.WithDecorator(route.Decorate))
	}
	opts = append(opts, asof.WithCutDecorator(histories))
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

	// A step-on process runs no migration and no release pass: `envoy-dispatch migrate` runs
	// them. It opens the database, trying again until it can, declares the health probe as it does
	// (store.HealthProbe over healthPurpose), and waits until the readiness gate's poll reads every
	// release prerequisite done on the shared pool, which /readyz reports meanwhile. A step-off process
	// migrates here and runs the release passes below, before it listens. Neither waits for a
	// history fill: each starts them in the background as it starts its store loops
	// (startStoreLoops), before it serves its application routes.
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
		// Per-process worker.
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
		// Boot pass.
		if err := database.MigrateForServing(ctx); err != nil {
			slog.Error("dispatch: migrate database", "error", explainMigrateError(err))
			os.Exit(1)
		}
	}
	// A rollback of the text_trees partitioning leaves text_trees a plain table with its partitioning
	// migrations still recorded, so this build's migrations run nothing and no partition could be
	// attached: refuse to start, with the recovery, rather than serve a table every display tree
	// store fails on.
	if err := store.CheckTextTreesPartitioned(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: text_trees is not partitioned; refusing to start", "error", err)
		// slog's text handler quotes the error and escapes the double quotes of the command it
		// ends with, so the command copied from that line would not run: print it as written too.
		fmt.Fprintln(os.Stderr, err)
		startup.exitBoot()
	}
	// The purpose pools this process opens beside the shared pool, each at its first use: the
	// health probe's (healthPurpose, declared as the database opened above), the listener pool every
	// LISTEN and dedicated connection is dialled from (listenPurpose), both at their declared sizes,
	// which no budget scales; and, at the sizes the budget gives them, the event horizon's
	// (events.HorizonPurpose), which the API's and the document service's Horizons both observe
	// through, the lease pool (leasePurpose, over duty's name and sizes), which is handed out only as
	// reservations (openLeasePool), and the two GitHub GraphQL lanes' (ratelimit.GraphQLLanes), which
	// every GitHub client of the process takes its slots through. The document service opens its own
	// three (docs.RoomsPurpose and the others), the events outbox's (outbox.PoolPurpose) is opened
	// where the outbox is built, and the display tree fill's (texttreefill.PoolPurpose) inside its
	// Run, which closes it. Shutdown closes the others (closePool): the health pool last, once the
	// shared pool has closed.
	startup.budget = budget
	startup.listen = store.NewPurposePool(database.Pool, listenPurpose)
	startup.horizon = store.NewPurposePool(database.Pool, budget.Of(events.HorizonPurpose))
	startup.leasePool = store.NewPurposePool(database.Pool, budget.Of(leasePurpose))
	startup.githubLanes = ratelimit.NewGraphQLLanes(database.Pool, budget)
	listen := startup.listen
	startup.listenDial = func(ctx context.Context) (*pgx.Conn, error) {
		return store.Hijack(ctx, database.Pool, listen)
	}
	// Every process reads display trees, even when its fill is disabled. Record its build before
	// it serves or starts retention; otherwise a peer could delete trees it still reads.
	if err := texttreefill.RecordBuild(ctx, database.Pool, buildCommit); err != nil {
		slog.Error("dispatch: record the display tree build", "error", err)
		startup.exitBoot()
	}
	// text_trees is partitioned by display-tree version (migration 20261221081302): a step-off boot
	// makes this version's partition before serving, so no store has to, and repairs it where a
	// newer build's retention left it detach-pending. A lock timeout, or another process's repair, is
	// tried again for textTreePartitionBootWindow; past that, or on any other error, the boot logs it
	// and serves: the first store at this version makes a missing partition, and the display tree
	// fill repairs a pending one before its first store. A step-on process runs no ensure at boot:
	// `envoy-dispatch migrate` made the partition, and where its ensure failed, the first store
	// at this version makes it, whenever that store comes (a row-writing loop's can come before the
	// readiness gate opens), and the fill, started once the gate has opened, repairs a pending one.
	if !boot.MigrateStep {
		if err := ensureTextTreePartitionAtBoot(ctx, database, pmdoc.DisplayTreeVersionNow(), textTreePartitionBootWindow); err != nil {
			slog.Error(textTreePartitionBootFailedLine, "error", err, "version", pmdoc.DisplayTreeVersionNow())
		}
	}
	logExtensionVersions(ctx, database.Pool, slog.Default(), "pg_textsearch")
	// The indexes a search of the present reads on search_items are built here, after a step-off
	// boot's migrations, where the table is small, and otherwise by a background task once the
	// process serves (buildSearchIndexesAtBoot, store's searchIndexes say why no migration builds
	// them). A step-on process builds none before it is ready: envoy-dispatch migrate builds them
	// where the table is small, and serve starts the background task once the process is ready
	// (startSearchIndexBuildOnceReady).
	var searchIndexesInBackground bool
	if !boot.MigrateStep {
		// Boot pass.
		searchIndexesInBackground = buildSearchIndexesAtBoot(ctx, database, boot.SearchIndexBackground)
	}

	// A test process told to creates the elements its manifest stages for the next version. The
	// switch is set before the first install and is apart from the manifest, so no reinstall
	// clears it.
	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn(createStagedLine, "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
	// A type is a node of the store, and the schema this process validates writes against and
	// serves to an editor is built from those nodes (migration 20261109051232). The first
	// install is here, beside the migration run: a process serving on a schema that is not the
	// store's would hold documents to types the deployment has moved on from, so a failure
	// stops the boot as a failed migration does. The reinstall on each change is a loop of its
	// own, started beside the other woken loops in startStoreLoops. Each opens the pool's
	// transactions, so each marks its context for the pool's nested-acquire guard
	// (poolguard.WithTransactionTracking).
	// Boot pass.
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		slog.Error("dispatch: install the block schema from the store", "error", err)
		startup.exitBoot()
	}

	// The change rows a Legion write recorded in the change log's outbox and never moved into
	// delivery_changes, its process killed between its commit and its drain, are moved before
	// this process serves (delivery.DrainPending, migration 20261117100001). While any process is
	// alive, the next drain of any process moves them (delivery.DrainPending states the bound);
	// this boot is what moves them when none was alive, and its drain's notification wakes every
	// hub listening by then. A drain that fails is logged and the boot goes on: the hub drains
	// before each read, and each Legion facts pass after its commit.
	// Boot pass.
	if moved, err := delivery.DrainPending(ctx, database.Pool); err != nil {
		slog.Warn("dispatch: move the delivery changes left pending into the change log; the hub's and the facts consumer's drains move them", "error", err)
	} else if moved > 0 {
		slog.Info("dispatch: moved the delivery changes left pending into the change log", "moved", moved)
	}

	// The repositories the merge window runs for: DISPATCH_MERGE_WINDOW_REPOS, and none where the
	// App's key is missing, since the window then does not run (githubapp.New answers no client, and
	// the same list starts the window in startGitHubLoops). Both Attributors take this one list,
	// this process's and the API's (built.MergeWindowRepos), so every writer that marks a link owes
	// the window the same reads, and a window that does not run is owed none. The delivery
	// reconcile, the intakes and the merge window share the one Attributor built here
	// (delivery.NewAttributor), and the API builds its own (api.NewDeps). This process's also
	// takes the window's approval check, none where the window does not run: its evaluator's
	// snapshots read approval by it, and its intake asks the reconcile for reads of it.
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
		// Fill the four reader tables and finish decisions phase 1 before serving. Each pass
		// commits its batches separately, so a process killed here leaves progress for the next.
		// Boot fill.
		for _, pass := range [...]struct {
			index   int
			failure string
		}{
			{documentSearchReleasePass, "dispatch: fill document_search for the documents stored before this release"},
			{sessionTitlesReleasePass, "dispatch: fill session_titles for the events stored before this release"},
			{versionCountsReleasePass, "dispatch: fill artifact_version_counts for the artifacts stored before this release"},
			{issueSessionsReleasePass, "dispatch: fill issue_sessions for the events stored before this release"},
			{decisionsReleasePass, "dispatch: the decisions step's backfill"},
		} {
			if err := releasePasses[pass.index].run(ctx, releaseEnv); err != nil {
				slog.Error(pass.failure, "error", err)
				os.Exit(1)
			}
		}

		// Migration 0148 indexes only lower-case document ids in anchors. Report the rows
		// an older release left outside that index, but keep serving if the count fails.
		if outside, err := database.AsksOutsideAnchorArtifactIndex(ctx); err != nil {
			slog.Warn("dispatch: count the anchored asks left out of asks_anchor_artifact_id", "error", err)
		} else if outside > 0 {
			slog.Warn("dispatch: anchored asks left out of asks_anchor_artifact_id: their anchor's artifact_id is not a lower-case document id, so settlement records no mark for them", "count", outside)
		}
		// Boot pass.
		if err := releasePasses[dashboardReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: publish dashboard assets", "error", err)
			os.Exit(1)
		}
	}

	// The store's construction reads no network: credentials come with the first request.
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

// textTreePartitionBootWindow is how long a step-off boot, or envoy-dispatch migrate before a
// rollout, tries again to make the partition of text_trees for its display-tree version
// (ensureTextTreePartitionAtBoot) after a lock timeout, or while another process holds the
// partition key for its own repair of a detach-pending partition. What it can meet is its own
// repair's FINALIZE, or a retention's detach or FINALIZE in another process: each single wait of
// theirs ends at its 14 s lock timeout with 55P03, which it tries again; one stuck in its own
// catalog work, or a rare chain of four or more lock waits that together pass 55 s, ends at the
// 55 s statement timeout with 57014, which it does not try again, since a statement timeout can be
// a genuinely slow statement, and the next fill pass repairs the partition; or another process's
// repair. So a minute outlasts any one wait.
const textTreePartitionBootWindow = time.Minute

// textTreePartitionBootPause is the pause between two tries of ensureTextTreePartitionAtBoot.
const textTreePartitionBootPause = 250 * time.Millisecond

// textTreePartitionBootFailedLine is the line a step-off boot logs when it could not make or repair
// the partition of its version, before it serves anyway, and envoy-dispatch migrate before it goes
// on.
const textTreePartitionBootFailedLine = "dispatch: make the display tree partition of this build's version; the first store at it makes a missing one, and the display tree fill repairs a pending one"

// ensureTextTreePartitionAtBoot makes text_trees' partition of version on database
// (store.EnsureTextTreePartition, recording it in the database's set of ensured versions),
// repairing it where a newer build's retention left it detach-pending, and tries again after each
// lock timeout (55P03) and each repair another process holds the partition key for
// (store.ErrTextTreePartitionRepairBusy) until within has passed since it began; it answers the
// error of its last try. A step-off boot runs it before the process serves, and envoy-dispatch
// migrate before the rollout; each logs that error and goes on: reads do not need the partition,
// and the first store at the version or the display tree fill makes or repairs it.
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

// defaultWebDistDir resolves the SPA build directory: configured (DISPATCH_WEB_DIST) when it is
// not empty, otherwise relative to the running binary. The binary lives at packages/envoy/dispatch
// (when built locally) or is installed elsewhere; we walk up to find packages/dispatch/web/dist.
func defaultWebDistDir(configured string) (string, error) {
	// The configured directory is made absolute and clean like every path below, so a value
	// spelled through `..` names the same directory the static handler joins requests under.
	if configured != "" {
		return filepath.Abs(configured)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// Resolve symlinks so we get the real on-disk binary path.
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	// Walk up looking for packages/dispatch/web/dist.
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
	// Fall back to a sibling layout: ../../dispatch/web/dist relative to binary.
	candidate := filepath.Join(filepath.Dir(exe), "..", "..", "dispatch", "web", "dist")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		abs, _ := filepath.Abs(candidate)
		return abs, nil
	}
	// Last resort: cwd-relative.
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, "packages", "dispatch", "web", "dist"), nil
}

// explainMigrateError wraps a migration failure that means the database server lacks what
// Dispatch's extensions need, with what that means operationally, and passes every other
// migration failure through unchanged:
//   - a missing CREATE permission on the vector extension (0072_embeddings_core.up.sql's `create
//     extension if not exists vector`): the deployment's own bootstrap (the cluster's master role,
//     which this application's migration role is not) must create the extension before this
//     Dispatch ever boots against this database - a one-time ops dependency, not a bug in the
//     migration retried;
//   - pg_textsearch (20261208053027_pg_textsearch.up.sql) on a server that ships none (0A000,
//     `extension "pg_textsearch" is not available`) or that does not preload its library (P0001,
//     raised by the extension's own script: "pg_textsearch library not loaded"): the server must
//     ship pg_textsearch and name it in shared_preload_libraries, which on Cloud SQL the flag
//     cloudsql.enable_pg_textsearch does.
//
// The classifier reads the stable SQLSTATE rather than matching the full error text, which a
// locale or Postgres version could change; Postgres's own unwrapped message names the extension,
// so each check still narrows to its one failure rather than every error of that code any
// migration could ever raise.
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

// dashboardPublishTimeout bounds the boot's publish of its dashboard build and the prune after it.
// A first publish writes the whole build, 45 files and 5.4 MB for the dashboard of 2026-10-27; a
// restart on a stored build writes nothing.
const dashboardPublishTimeout = 60 * time.Second

// createStagedLine is the line a test process logs at boot when DISPATCH_TEST_CREATE_STAGED=1
// makes every element its block schema stages for the next version creatable
// (pmdoc.CreateStagedForTest).
const createStagedLine = "dispatch: this test process creates the elements its block schema stages for the next version"

// searchFillDeferredLine is the line a process logs once at boot when DISPATCH_SEARCH_FILL=off
// keeps it from starting the keyword fill.
const searchFillDeferredLine = "dispatch: the keyword fill is deferred; this process fills no keyword table"

// searchFillTables are the tables the keyword fill writes: search_text_versions, the keyword
// table, and search_text_versions_fill, its cursor. searchFillTableHoldsRow writes their names into
// SQL, so they are fixed here and never read from input. The fill's process also writes
// search_text_versions_spec, through the fill's background pass, whose rows the boot line does not
// report: the line reports whether the keyword table and its cursor hold a row, and a mark says
// nothing about whether the fill wrote, since a mark can outlive the row it names. A fill of an
// earlier build, which knows no mark, empties the keyword table of a reset log, writes the cursor
// row again and leaves the marks. Each mark carries the token of the cursor row it was written
// under, and the cursor row written again takes a new one, so the keyword relation
// (store.TextVersions) reads each such mark as none; the first sweep of the next hold of this
// build's pass deletes them, and the restore (envoy-dispatch keyword-versions-restore) deletes
// them and writes no row. A reset of this build's fill deletes every mark.
var searchFillTables = [...]string{"search_text_versions", "search_text_versions_fill"}

// searchFillReadBounds are the three bounds of each read of searchFillTableRows. Each read sets
// lock_timeout and statement_timeout in a transaction of its own, so Postgres itself ends a read
// that waits for a lock on its table (55P03, after lock) or that runs on for any reason (57014,
// after statement), and no read is left running at the server once the boot moves on. client is
// the client's own deadline for each table, for a server that answers nothing: pgx then closes the
// connection and asks the server to cancel the statement. The two reads run one after the other
// before the server listens, so they delay the boot by at most twice client in all; a lock on a
// table alone delays it by about lock for that table. A test process may stage client past its run
// instead (bootConfig.SearchFillReadTimeout).
type searchFillReadBounds struct{ lock, statement, client time.Duration }

// A deployment's lock timeout of the reads, and the margins the other two bounds keep past it. The
// statement timeout sits searchFillTableStatementMargin past the lock timeout, so a read that waits
// for a lock ends with 55P03 and never 57014. The client's deadline also covers taking a connection
// from the pool, a dial or a wait for a free one included, so it sits searchFillTableClientMargin
// past the statement timeout: a slow dial still leaves the server's own errors to end the read.
// A deployment's bounds are 5, 6 and 10 s.
const (
	searchFillTableLockTimeout     = 5 * time.Second
	searchFillTableStatementMargin = time.Second
	searchFillTableClientMargin    = 4 * time.Second
)

// searchFillTableLockTimeoutFloor is the shortest lock timeout resolveBootConfig takes from
// DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT. searchFillTableHoldsRow sends each timeout to Postgres in
// whole milliseconds, and Postgres reads a lock_timeout of 0 as no lock timeout, so a shorter one
// would leave a read that waits for a lock to end at the statement timeout, with 57014 and not
// 55P03.
const searchFillTableLockTimeoutFloor = time.Millisecond

// searchFillBounds are the read bounds with lock as the lock timeout, and zero is a deployment's,
// searchFillTableLockTimeout (bootConfig.SearchFillLockTimeout, which only a test process sets,
// and never below searchFillTableLockTimeoutFloor). The other two bounds keep their margins past
// it whatever lock is, so no setting can order them otherwise.
func searchFillBounds(lock time.Duration) searchFillReadBounds {
	if lock <= 0 {
		lock = searchFillTableLockTimeout
	}
	statement := lock + searchFillTableStatementMargin
	return searchFillReadBounds{lock: lock, statement: statement, client: statement + searchFillTableClientMargin}
}

// searchFillTableRows answers the deferral line's fields that say whether each of
// searchFillTables holds a row: <table>_rows=none or some, read by searchFillTableHoldsRow within
// bounds, the client's deadline armed on clk. A read that fails, a timeout included, gives
// <table>_rows=unknown and the error in <table>_rows_error, and the boot goes on: the line reports
// the tables and never decides whether the process starts. The line is how a deployment learns,
// from the boot log alone, that a process booted with the fill off found both tables empty.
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

// searchFillTableHoldsRow reads whether table holds a row by
// `select exists(select 1 from public.<table>)`, which reads no column and stops at the first
// visible row; it may scan dead rows before that one, which the statement timeout bounds. It reads
// in a read-only transaction of its own that first sets bounds' lock and statement timeouts, local
// to that transaction, under bounds' client deadline armed on clk: clock.Real in main, and a test's
// clocktest.Fake that the test never moves, so only Postgres's own timeouts end the read. The read
// takes ACCESS SHARE on the table and holds it until that transaction rolls back (the deferred
// Rollback) or its connection ends, normally milliseconds after the read; no statement timeout
// bounds how long it holds it. Row writes go on beside it, but a TRUNCATE or another statement that
// wants ACCESS EXCLUSIVE waits behind it for that long.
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

// openFileStore is the uploaded-file store boot names (files.Open: gs://<bucket> is a Cloud
// Storage bucket, a bare name an S3 bucket), or nil when DISPATCH_FILE_STORE_BUCKET is unset,
// which keeps every file in Postgres. A nil interface, never a typed nil, so every caller's nil
// check reads the setting.
func openFileStore(ctx context.Context, boot bootConfig) (files.Store, error) {
	if boot.FileStoreBucket == "" {
		return nil, nil
	}
	return files.Open(ctx, boot.FileStoreBucket)
}

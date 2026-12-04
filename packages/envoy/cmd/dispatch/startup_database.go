package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (startup *startupState) openDatabase() {
	ctx, boot, appCfg := startup.ctx, startup.boot, startup.appCfg
	database, err := store.Open(ctx, boot.DatabaseURL)
	if err != nil {
		slog.Error("dispatch: open database", "error", err)
		os.Exit(1)
	}
	if err := database.Migrate(ctx); err != nil {
		slog.Error("dispatch: migrate database", "error", explainMigrateError(err))
		os.Exit(1)
	}

	// A test process told to creates the elements its manifest stages for the next version. The
	// switch is set before the first install and is apart from the manifest, so no reinstall
	// clears it.
	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn("dispatch: this test process creates the elements its block schema stages for the next version", "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
	// A type is a node of the store, and the schema this process validates writes against and
	// serves to an editor is built from those nodes (migration 20261109051232). The first
	// install is here, beside the migration run: a process serving on a schema that is not the
	// store's would hold documents to types the deployment has moved on from, so a failure
	// stops the boot as a failed migration does. The reinstall on each change is a loop of its
	// own, started beside the other woken loops below. Each opens the pool's transactions, so
	// each marks its context for the pool's nested-acquire guard (store.WithTransactionTracking).
	if err := schemanodes.InstallFromStore(store.WithTransactionTracking(ctx), database.Pool); err != nil {
		slog.Error("dispatch: install the block schema from the store", "error", err)
		os.Exit(1)
	}

	// The change rows a Legion write recorded in the change log's outbox and never moved into
	// delivery_changes, its process killed between its commit and its drain, are moved before
	// this process serves (delivery.DrainPending, migration 20261117100001). While any process is
	// alive, the next drain of any process moves them (delivery.DrainPending states the bound);
	// this boot is what moves them when none was alive, and its drain's notification wakes every
	// hub listening by then. A drain that fails is logged and the boot goes on: the hub drains
	// before each read, and each Legion facts pass after its commit.
	if moved, err := delivery.DrainPending(ctx, database.Pool); err != nil {
		slog.Warn("dispatch: move the delivery changes left pending into the change log; the hub's and the facts consumer's drains move them", "error", err)
	} else if moved > 0 {
		slog.Info("dispatch: moved the delivery changes left pending into the change log", "moved", moved)
	}

	// The rename pairs are read once, here, before any part that reads them is built: the API,
	// the delivery reconcile and intakes and the CI reconcile are each given this one value
	// (refs.Renames). The delivery reconcile and the intakes share the one Attributor built of it
	// here (delivery.NewAttributor), and the API builds its own of the same pairs (api.NewDeps).
	// A read that fails does not stop the boot: it is logged, it is one failure in the rename
	// pass's summary below (renameRepositories), and the process serves with no pairs, so an old
	// name reads as a repository of its own until a later boot reads the pairs.
	renamesCtx, cancelRenames := context.WithTimeout(ctx, repoRenamesReadTimeout)
	renamePairs, renamesErr := store.ReadRepoRenames(renamesCtx, database.Pool)
	cancelRenames()
	if renamesErr != nil {
		slog.Error("dispatch: read the renamed repositories' pairs; serving with none", "error", renamesErr)
	}
	renames := refs.NewRenames(renamePairs)
	// The repositories the merge window runs for: DISPATCH_MERGE_WINDOW_REPOS, and none where the
	// App's key is missing, since the window then does not run (githubapp.New answers no client, and
	// the same list starts the window below). Both Attributors take this one list,
	// this process's and the API's (built.MergeWindowRepos), so every writer that marks a link owes
	// the window the same reads, and a window that does not run is owed none.
	mergeWindow := boot.MergeWindowRepos
	if appCfg == nil || appCfg.PEM == "" {
		mergeWindow = nil
	}
	attributor := delivery.NewAttributor(renames).WithMergeWindow(mergeWindow)

	// document_search (migration 20261101182447) holds each document's latest search vector,
	// 20261101182454's trigger keeps it in step from the deploy on, and this fills it for the
	// documents stored before that. It runs here, in committed batches, rather than as migration
	// 20261101182501: one transaction over artifact_versions measured 35.5 s on a
	// production-shaped database, and 20261101182454's trigger makes every concurrent version
	// write to a document the pass has already written wait that whole transaction out
	// (20261101182501's comment holds the measurement).
	//
	// A failure stops the boot, unlike the count below: this release's search reads
	// document_search alone, so a process that served with the table unfilled would answer a
	// search with documents missing. The rolling deploy keeps that correct - the release
	// before this one serves every request until this process has filled the table and begins
	// serving.
	if filled, err := database.FillDocumentSearch(ctx); err != nil {
		slog.Error("dispatch: fill document_search for the documents stored before this release", "error", err)
		os.Exit(1)
	} else if filled > 0 {
		slog.Info("dispatch: filled document_search for the documents stored before this release", "rows", filled)
	}

	// session_titles (migration 20261117100008) holds each session's newest stamped title,
	// 20261117100015's trigger keeps it in step from the deploy on, and this fills it for the
	// events stored before that, in committed batches, for document_search's reason above
	// (20261117100016's comment). Production runs two replicas under `strategy: RollingUpdate`.
	// This pod listens only after the fill, so the old pods serve while it migrates and fills.
	// The old build reads titles from events, and the trigger stores the titles the old pods write.
	// A failed fill exits this pod, stops the rollout and leaves the old pods serving: with the
	// table unfilled, delivery.ResolveSessionTitles would name every earlier session by its id.
	if filled, err := database.FillSessionTitles(ctx); err != nil {
		slog.Error("dispatch: fill session_titles for the events stored before this release", "error", err)
		os.Exit(1)
	} else if filled > 0 {
		slog.Info("dispatch: filled session_titles for the events stored before this release", "rows", filled)
	}

	// The decisions step's first phase (docs.DecisionStep): every asks and ask_followers row the
	// release before wrote is stated on its ask's node and marked, in committed batches, before
	// this process serves, as document_search is filled above. A reading's check of its ask takes
	// the answer from the node, which reads an ask the backfill has not stated as open, so a
	// failure stops the boot, and the release before keeps serving in a roll until this process
	// can. The process waits here for the step's lock only while the first phase owes a row, so a
	// process that holds the lock, stalled or not, keeps no boot waiting when nothing is owed. Its
	// catch-up and its later passes run on its own tick once the server listens, below: the boot
	// reads only what the first phase reads, so a table it does not need, held by another
	// transaction, keeps no process from serving.
	// kept for one release: decisions-step
	decisionStep := docs.NewDecisionStep(database, buildCommit, nil)
	// kept for one release: decisions-step
	if !boot.HoldDecisionsStep {
		if err := decisionStep.Boot(ctx); err != nil {
			slog.Error("dispatch: the decisions step's backfill", "error", err)
			os.Exit(1)
		}
	}

	// asks_anchor_artifact_id (migration 0148) indexes the anchors whose artifact_id is a
	// lower-case document id, the form every server-written anchor carries. A row an earlier
	// release stored with another spelling is left out, and settlement records no mark for it:
	// the migration refuses no such row, so the log is where its count is visible. A count that
	// fails is a log line too, never a boot that stops: the server serves without it.
	if outside, err := database.AsksOutsideAnchorArtifactIndex(ctx); err != nil {
		slog.Warn("dispatch: count the anchored asks left out of asks_anchor_artifact_id", "error", err)
	} else if outside > 0 {
		slog.Warn("dispatch: anchored asks left out of asks_anchor_artifact_id: their anchor's artifact_id is not a lower-case document id, so settlement records no mark for them", "count", outside)
	}

	webDistDir, err := defaultWebDistDir(boot.WebDist)
	if err != nil {
		slog.Error("dispatch: resolve web dist dir", "error", err)
		os.Exit(1)
	}
	// The build's assets are in the database before the process serves, before it binds its port
	// or adopts the socket DISPATCH_LISTEN_FD names, so a page of this build that another process
	// serves, during a rolling update or a rollback, finds its chunks here, and this process
	// answers another build's from there (dashboard.Store below). A process that cannot publish
	// exits before it is ready, and a rolling update keeps the processes it would have replaced.
	// The build is what the process registers below as the build it serves, and its entry chunk
	// what GET /api/v1/dashboard/builds answers as this process's and GET /api/v2/dashboard-builds
	// marks as serving.
	dashboardBuild, err := publishDashboard(store.WithTransactionTracking(ctx), database.Pool, webDistDir, dashboardPublishTimeout)
	if err != nil {
		slog.Error("dispatch: publish dashboard assets", "error", err)
		os.Exit(1)
	}

	// The store's construction reads no network: credentials come with the first request.
	fileStore, err := openFileStore(ctx, boot)
	if err != nil {
		slog.Error("dispatch: configure the file store", "error", err)
		os.Exit(1)
	}
	if fileStore != nil {
		slog.Info("dispatch: storing uploaded files in a bucket", "bucket", boot.FileStoreBucket)
	}
	startup.database = database
	startup.renamePairs = renamePairs
	startup.renamesErr = renamesErr
	startup.renames = renames
	startup.mergeWindow = mergeWindow
	startup.attributor = attributor
	startup.webDistDir = webDistDir
	startup.dashboardBuild = dashboardBuild
	startup.fileStore = fileStore
	startup.decisionStep = decisionStep
}

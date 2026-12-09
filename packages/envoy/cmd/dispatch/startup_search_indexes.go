package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchIndexSyncLimit is the largest table, by pg_total_relation_size (its heap, its TOAST and
// every index it has), on which the boot builds the indexes BuildSearchIndexes builds on it before
// it serves: search_items for the search indexes, and embeddings for the binary meaning graphs,
// each table on its own size. Every database a test, a developer or the browser harness boots on
// is kilobytes to a few megabytes, so each of them serves with search ready from its first
// request, as when a migration built them: on a test's table of 16 kB the ten builds of the bm25
// and GIN indexes took 1.0 s, most of it each concurrent build's own commits and waits, and on a
// synthetic table of 63 MB at this limit (22,000 items, 23 MB of text) 6.3 s, with the runner's
// build settings on PostgreSQL 18.6 and pg_textsearch 1.5.1. A deployment holds far more: at
// production's 3.84 GB of text the builds took 18 min 22 s (store's searchIndexes says what each
// took), past the 10 minutes pulumi-kubernetes waits for the app Deployment's rollout, and a bm25
// build cannot be stopped once it scans; and the two binary graphs read about 23 GB of
// production's vectors (store's meaningIndexes). Past this size the boot leaves a table's indexes
// to a background task of the serving process (api.RunSearchIndexBuild).
const searchIndexSyncLimit = 64 << 20

// searchIndexBootHooks are the test hooks of the boot's build of the search indexes: searchItems
// and embeddings read that table as larger than searchIndexSyncLimit whatever its size
// (DISPATCH_TEST_SEARCH_INDEX_BACKGROUND, DISPATCH_TEST_MEANING_GRAPH_BACKGROUND), and retry is
// the background build's interval between tries, api.SearchIndexBuildRetry where no test shortens
// it (DISPATCH_TEST_SEARCH_INDEX_RETRY).
type searchIndexBootHooks struct {
	searchItems, embeddings bool
	retry                   time.Duration
}

// searchIndexBootHooksOf is boot's hooks of the build of the search indexes.
func searchIndexBootHooksOf(boot bootConfig) searchIndexBootHooks {
	retry := api.SearchIndexBuildRetry
	if boot.SearchIndexRetry > 0 {
		retry = boot.SearchIndexRetry
	}
	return searchIndexBootHooks{searchItems: boot.SearchIndexBackground, embeddings: boot.MeaningGraphBackground, retry: retry}
}

// bootIndexTable is one table whose indexes store.BuildSearchIndexes builds, as the boot reads it
// to decide whether it builds them before it serves: what names its indexes in a line, ready
// reads whether every one of them is built, size reads the table's pg_total_relation_size, and
// force is its test hook, which reads it as past searchIndexSyncLimit.
type bootIndexTable struct {
	table  string
	what   string
	builds store.SearchIndexTables
	ready  func(context.Context) (bool, error)
	size   func(context.Context) (int64, error)
	force  bool
}

// bootIndexTables is search_items, whose search indexes a search of the present reads, and
// embeddings, whose binary meaning graphs its comment and document arms walk once built, as
// database reads them under hooks.
func bootIndexTables(database *store.Store, hooks searchIndexBootHooks) []bootIndexTable {
	return []bootIndexTable{
		{"search_items", "the search indexes", store.SearchItemsTable, database.SearchIndexesReady, database.SearchItemsSize, hooks.searchItems},
		{"embeddings", "the binary meaning graphs", store.EmbeddingsTable, database.MeaningIndexesReady, database.EmbeddingsSize, hooks.embeddings},
	}
}

// planSearchIndexesAtBoot decides for each of tables, on its own readings alone, whether the boot
// builds its indexes before it serves (before) or leaves them to the background task
// (background), or neither, where every one of them is built already, as on every boot after the
// first. A table goes to the background where the read of whether its indexes are built or of its
// size fails, logged at ERROR, and where it is larger than searchIndexSyncLimit or its test hook
// reads it so, logged with its size (searchIndexesBackgroundLine); otherwise its indexes are
// built before serving. No reading of one table moves another: a small search_items keeps its
// search indexes built before the process serves, so a search of the present answers from the
// first request, whatever the size of embeddings and whether the read of the graphs fails, and
// the graphs go to the background on embeddings' own readings.
func planSearchIndexesAtBoot(ctx context.Context, tables []bootIndexTable) (before, background store.SearchIndexTables) {
	for _, table := range tables {
		ready, err := table.ready(ctx)
		if err != nil {
			slog.Error("dispatch: reading whether "+table.what+" are built failed; building them in the background", "table", table.table, "error", err)
			background |= table.builds
			continue
		}
		if ready {
			continue
		}
		bytes, err := table.size(ctx)
		if err != nil {
			slog.Error("dispatch: reading the size of "+table.table+" failed; building "+table.what+" in the background", "error", err)
			background |= table.builds
			continue
		}
		if table.force || bytes > searchIndexSyncLimit {
			slog.Info(searchIndexesBackgroundLine, "table", table.table, "bytes", bytes, "limit_bytes", searchIndexSyncLimit, "test_hook", table.force)
			background |= table.builds
			continue
		}
		before |= table.builds
	}
	return before, background
}

// buildSearchIndexesAtBoot runs after the boot's migrations and answers whether it left the
// indexes of any table to the background task, which startStoreLoops then starts. It decides for
// each table alone (planSearchIndexesAtBoot), and builds before it serves the indexes of those it
// decided so (buildSearchIndexesBeforeServing); a build that fails or waits too long leaves them
// to the background task too, logged, rather than stop the boot: everything but a search of the
// present serves without them, a search of the present refuses until the search indexes are built
// (api's searchIndexesReady), and a meaning statement runs its comment and document arms on the
// float graph until the binary graphs are (api's meaningWalkNow).
func buildSearchIndexesAtBoot(ctx context.Context, database *store.Store, hooks searchIndexBootHooks) bool {
	before, background := planSearchIndexesAtBoot(ctx, bootIndexTables(database, hooks))
	if before != 0 && !buildSearchIndexesBeforeServing(ctx, database, before, hooks.retry) {
		background |= before
	}
	return background != 0
}

// buildSearchIndexesBeforeServing builds the indexes of tables (store.BuildSearchIndexesOn) and
// answers whether it built them. While another session holds the build's key it tries again
// after a pause, with the pauses of the migration runner's poll for its key
// (store.KeyPollFirstPause, store.NextKeyPollPause), for at most wait, the background task's
// interval between its own tries, and then answers false, logging searchIndexBootWaitLine, so the
// background task takes the build over: on a table this small the holder is mostly another
// process building the same small table, which ends within that wait, but it can be one building
// the binary graphs of a large embeddings, or the backend of one killed in mid-build, which hold
// the key for tens of minutes, and a boot waiting on them would not serve. A build that fails
// answers false at once, logged at ERROR.
func buildSearchIndexesBeforeServing(ctx context.Context, database *store.Store, tables store.SearchIndexTables, wait time.Duration) bool {
	started := time.Now()
	pause := store.KeyPollFirstPause
	waited := false
	for {
		built, err := database.BuildSearchIndexesOn(ctx, tables)
		if err == nil {
			slog.Info(searchIndexesBeforeServingLine, "built", len(built), "took", time.Since(started).String())
			return true
		}
		if !errors.Is(err, store.ErrSearchIndexBuildHeld) {
			slog.Error("dispatch: building the search indexes before serving failed; building them in the background", "error", err, "built", built)
			return false
		}
		left := wait - time.Since(started)
		if left <= 0 {
			slog.Info(searchIndexBootWaitLine, "key", store.SearchIndexLockKey, "waited", time.Since(started).String())
			return false
		}
		if !waited {
			waited = true
			slog.Info("dispatch: another session holds the search index build's advisory lock; waiting for it", "key", store.SearchIndexLockKey, "at_most", wait.String())
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(pause, left)):
		}
		pause = store.NextKeyPollPause(pause)
	}
}

// The boot's lines on the indexes it found missing: built before serving, a table's indexes left
// to the background task for its size, and a build before serving whose key another session held
// past the wait.
const (
	searchIndexesBeforeServingLine = "dispatch: built the search indexes before serving"
	searchIndexesBackgroundLine    = "dispatch: a table is too large to build its indexes before serving; building them in the background while this process serves"
	searchIndexBootWaitLine        = "dispatch: another session held the search index build's advisory lock past the boot's wait; building the indexes in the background while this process serves"
)

// startSearchIndexBuild starts the background build of the search indexes where the boot left it
// to the background (buildSearchIndexesAtBoot), on the process's context, so it stops with the
// server; a build it is in the middle of then runs on in its backend to the index's end
// (store.BuildSearchIndexes). Its retry is api.SearchIndexBuildRetry, or
// DISPATCH_TEST_SEARCH_INDEX_RETRY's under the test hooks.
func (startup *startupState) startSearchIndexBuild() {
	if !startup.searchIndexesInBackground {
		return
	}
	go api.RunSearchIndexBuild(startup.ctx, startup.database, searchIndexBootHooksOf(startup.boot).retry)
}

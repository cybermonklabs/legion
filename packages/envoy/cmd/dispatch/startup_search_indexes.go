package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchIndexSyncLimit is the largest search_items, by pg_total_relation_size (its heap, its
// TOAST and every index it has), on which the boot builds the search indexes before it serves.
// Every database a test, a developer or the browser harness boots on is kilobytes to a few
// megabytes, so each of them serves with search ready from its first request, as when a
// migration built them: on a test's table of 16 kB the ten builds took 1.0 s, most of it each
// concurrent build's own commits and waits, and on a synthetic table of 63 MB at this limit (22,000
// items, 23 MB of text) 6.3 s, with the runner's build settings on PostgreSQL 18.6 and
// pg_textsearch 1.5.1. A deployment holds far more: at production's 3.84 GB of text the builds
// took 18 min 22 s (store's searchIndexes says what each took), past the 10 minutes
// pulumi-kubernetes waits for the app Deployment's rollout, and a bm25 build cannot be stopped once
// it scans. Past this size the boot leaves them to a background task of the serving process
// (api.RunSearchIndexBuild).
const searchIndexSyncLimit = 64 << 20

// searchIndexSyncFirstPause and searchIndexSyncMaxPause bound the sleep between two tries of the
// build's advisory key while another session holds it on a table small enough to build before
// serving: another process booting on the same database builds them within seconds, so the first
// pause is short, and the backoff keeps a long holder from being asked many times a second.
const (
	searchIndexSyncFirstPause = 50 * time.Millisecond
	searchIndexSyncMaxPause   = time.Second
)

// buildSearchIndexesAtBoot runs after the boot's migrations and answers whether the search
// indexes are left to the background task, which startStoreLoops then starts. Where every index is
// built already, as on every boot after the first, it answers false and builds nothing. Where
// search_items is larger than searchIndexSyncLimit, or forceBackground says to read it so (the test
// hook DISPATCH_TEST_SEARCH_INDEX_BACKGROUND), it answers true, logging the size. Otherwise it
// builds them here, before the process serves (store.BuildSearchIndexes), and while another
// session holds the build's key, which on so small a table is another process building them at the
// same time, it tries again after a pause until the key is granted and finds them built. A read or
// a build that fails leaves them to the background task, logged, rather than stop the boot:
// everything but a search of the present serves without them, and a search of the present refuses
// until they are built (api's searchIndexesReady).
func buildSearchIndexesAtBoot(ctx context.Context, database *store.Store, forceBackground bool) bool {
	ready, err := database.SearchIndexesReady(ctx)
	if err != nil {
		slog.Error("dispatch: reading whether the search indexes are built failed; building them in the background", "error", err)
		return true
	}
	if ready {
		return false
	}
	size, err := database.SearchItemsSize(ctx)
	if err != nil {
		slog.Error("dispatch: reading the size of search_items failed; building the search indexes in the background", "error", err)
		return true
	}
	if forceBackground || size > searchIndexSyncLimit {
		slog.Info(searchIndexesBackgroundLine, "search_items_bytes", size, "limit_bytes", searchIndexSyncLimit, "test_hook", forceBackground)
		return true
	}
	started := time.Now()
	pause := searchIndexSyncFirstPause
	waited := false
	for {
		built, err := database.BuildSearchIndexes(ctx)
		if err == nil {
			slog.Info(searchIndexesBeforeServingLine, "built", len(built), "search_items_bytes", size, "took", time.Since(started).String())
			return false
		}
		if !errors.Is(err, store.ErrSearchIndexBuildHeld) {
			slog.Error("dispatch: building the search indexes before serving failed; building them in the background", "error", err, "built", built)
			return true
		}
		if !waited {
			waited = true
			slog.Info("dispatch: another session holds the search index build's advisory lock; waiting for it", "key", store.SearchIndexLockKey)
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(pause):
		}
		pause = min(2*pause, searchIndexSyncMaxPause)
	}
}

// The boot's two lines on the search indexes it found missing: built before serving, or left to
// the background task.
const (
	searchIndexesBeforeServingLine = "dispatch: built the search indexes before serving"
	searchIndexesBackgroundLine    = "dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves"
)

// startSearchIndexBuild starts the background build of the search indexes where the boot left it
// to the background (buildSearchIndexesAtBoot), on the process's context, so it stops with the
// server. Its retry is api.SearchIndexBuildRetry, or DISPATCH_TEST_SEARCH_INDEX_RETRY's under the
// test hooks.
func (startup *startupState) startSearchIndexBuild() {
	if !startup.searchIndexesInBackground {
		return
	}
	retry := api.SearchIndexBuildRetry
	if startup.boot.SearchIndexRetry > 0 {
		retry = startup.boot.SearchIndexRetry
	}
	go api.RunSearchIndexBuild(startup.ctx, startup.database, retry)
}

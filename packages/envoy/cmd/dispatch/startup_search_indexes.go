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
// it serves: search_items for the search indexes, and embeddings for the binary meaning graphs.
// Every database a test, a developer or the browser harness boots on is kilobytes to a few
// megabytes, so each of them serves with search ready from its first request, as when a
// migration built them: on a test's table of 16 kB the ten builds of the bm25 and GIN indexes
// took 1.0 s, most of it each concurrent build's own commits and waits, and on a synthetic table
// of 63 MB at this limit (22,000 items, 23 MB of text) 6.3 s, with the runner's build settings on
// PostgreSQL 18.6 and pg_textsearch 1.5.1. A deployment holds far more: at production's 3.84 GB of
// text the builds took 18 min 22 s (store's searchIndexes says what each took), past the 10
// minutes pulumi-kubernetes waits for the app Deployment's rollout, and a bm25 build cannot be
// stopped once it scans; and the two binary graphs read about 23 GB of production's vectors
// (store's meaningIndexes). Past this size the boot leaves them to a background task of the
// serving process (api.RunSearchIndexBuild).
const searchIndexSyncLimit = 64 << 20

// buildSearchIndexesAtBoot runs after the boot's migrations and answers whether the indexes
// BuildSearchIndexes builds are left to the background task, which startStoreLoops then starts.
// Where every one is built already, the search indexes (store.SearchIndexesReady) and the binary
// meaning graphs (store.MeaningIndexesReady), as on every boot after the first, it answers false
// and builds nothing. Where the table of an index still to build, search_items or embeddings, is
// larger than searchIndexSyncLimit, or forceBackground says to read it so (the test hook
// DISPATCH_TEST_SEARCH_INDEX_BACKGROUND), it answers true, logging the sizes. Otherwise it builds
// them here, before the process serves (store.BuildSearchIndexes), and while another session
// holds the build's key, which on so small a table is another process building them at the same
// time, it tries again after a pause until the key is granted and finds them built, with the
// pauses of the migration runner's poll for its key (store.KeyPollFirstPause,
// store.NextKeyPollPause). A read or a build that fails leaves them to the background task,
// logged, rather than stop the boot: everything but a search of the present serves without them,
// a search of the present refuses until the search indexes are built (api's searchIndexesReady),
// and a meaning statement runs its comment and document arms on the float graph until the binary
// graphs are (api's meaningWalkNow).
func buildSearchIndexesAtBoot(ctx context.Context, database *store.Store, forceBackground bool) bool {
	searchReady, err := database.SearchIndexesReady(ctx)
	if err != nil {
		slog.Error("dispatch: reading whether the search indexes are built failed; building them in the background", "error", err)
		return true
	}
	meaningReady, err := database.MeaningIndexesReady(ctx)
	if err != nil {
		slog.Error("dispatch: reading whether the binary meaning graphs are built failed; building them in the background", "error", err)
		return true
	}
	if searchReady && meaningReady {
		return false
	}
	// The size of each table whose indexes are still to build, and -1 for one whose are built.
	searchBytes, meaningBytes := int64(-1), int64(-1)
	if !searchReady {
		if searchBytes, err = database.SearchItemsSize(ctx); err != nil {
			slog.Error("dispatch: reading the size of search_items failed; building the search indexes in the background", "error", err)
			return true
		}
	}
	if !meaningReady {
		if meaningBytes, err = database.EmbeddingsSize(ctx); err != nil {
			slog.Error("dispatch: reading the size of embeddings failed; building the binary meaning graphs in the background", "error", err)
			return true
		}
	}
	if forceBackground || searchBytes > searchIndexSyncLimit || meaningBytes > searchIndexSyncLimit {
		slog.Info(searchIndexesBackgroundLine, "search_items_bytes", searchBytes, "embeddings_bytes", meaningBytes,
			"limit_bytes", searchIndexSyncLimit, "test_hook", forceBackground)
		return true
	}
	started := time.Now()
	pause := store.KeyPollFirstPause
	waited := false
	for {
		built, err := database.BuildSearchIndexes(ctx)
		if err == nil {
			slog.Info(searchIndexesBeforeServingLine, "built", len(built), "search_items_bytes", searchBytes, "embeddings_bytes", meaningBytes,
				"took", time.Since(started).String())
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
		pause = store.NextKeyPollPause(pause)
	}
}

// The boot's two lines on the indexes it found missing: built before serving, or left to the
// background task. A size of -1 on either names a table whose indexes were built already.
const (
	searchIndexesBeforeServingLine = "dispatch: built the search indexes before serving"
	searchIndexesBackgroundLine    = "dispatch: a table to index is too large to build its search indexes before serving; building them in the background while this process serves"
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

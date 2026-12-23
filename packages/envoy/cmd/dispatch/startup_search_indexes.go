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
// migration built them: on a test's table of 16 kB the ten builds of the bm25 and GIN indexes
// took 1.0 s, most of it each concurrent build's own commits and waits, and on a synthetic table
// of 63 MB at this limit (22,000 items, 23 MB of text) 6.3 s, with the runner's build settings on
// PostgreSQL 18.6 and pg_textsearch 1.5.1. A deployment holds far more: at production's 3.84 GB of
// text the builds took 18 min 22 s on a fast host and over an hour on production under its load
// (store's searchIndexes says what each took), past the 10 minutes pulumi-kubernetes waits for the
// app Deployment's rollout, and a bm25 build cannot be stopped once it scans. Past this size the
// boot leaves them to a background task of a worker process (api.RunSearchIndexBuild), and a
// search of the present reads around the ones not built yet meanwhile (api's searchIndexesMissing).
const searchIndexSyncLimit = 64 << 20

// buildSearchIndexesAtBoot runs after the boot's migrations and answers whether the search
// indexes are left to the background task, which startStoreLoops then starts. Where every index is
// built already, as on every boot after the first, it answers false and builds nothing. Where
// search_items is larger than searchIndexSyncLimit, or forceBackground says to read it so (the test
// hook DISPATCH_TEST_SEARCH_INDEX_BACKGROUND), it answers true, logging the size. Otherwise it
// builds them here, before the process serves (store.BuildSearchIndexes), and while another
// session holds the build's key, which on so small a table is another process building them at the
// same time, it tries again after a pause until the key is granted and finds them built, with the
// pauses of the migration runner's poll for its key (store.KeyPollFirstPause,
// store.NextKeyPollPause). A read or a build that fails leaves them to the background task, logged,
// rather than stop the boot: everything serves without them, and a search of the present reads
// around the ones that are not built (api's searchIndexesMissing). Where runner's roles do not run
// that task (jobSearchIndexBuild), each line that leaves the indexes to the background names a
// worker process as their builder.
func buildSearchIndexesAtBoot(ctx context.Context, database *store.Store, runner *jobRunner, forceBackground bool) bool {
	background, backgroundLine := "building the search indexes in the background", searchIndexesBackgroundLine
	if !runner.allows(jobSearchIndexBuild) {
		background, backgroundLine = "a worker process builds the search indexes in the background", searchIndexesWorkerBuildsLine
	}
	ready, err := database.SearchIndexesReady(ctx)
	if err != nil {
		slog.Error("dispatch: reading whether the search indexes are built failed; "+background, "error", err)
		return true
	}
	if ready {
		return false
	}
	size, err := database.SearchItemsSize(ctx)
	if err != nil {
		slog.Error("dispatch: reading the size of search_items failed; "+background, "error", err)
		return true
	}
	if forceBackground || size > searchIndexSyncLimit {
		slog.Info(backgroundLine, "search_items_bytes", size, "limit_bytes", searchIndexSyncLimit, "test_hook", forceBackground)
		return true
	}
	started := time.Now()
	pause := store.KeyPollFirstPause
	waited := false
	for {
		built, err := database.BuildSearchIndexes(ctx)
		if err == nil {
			slog.Info(searchIndexesBeforeServingLine, "built", len(built), "search_items_bytes", size, "took", time.Since(started).String())
			return false
		}
		if !errors.Is(err, store.ErrSearchIndexBuildHeld) {
			slog.Error("dispatch: building the search indexes before serving failed; "+background, "error", err, "built", built)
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

// The boot's lines on the search indexes it found missing: built before serving, or left to the
// background task of this process or of a worker process.
const (
	searchIndexesBeforeServingLine = "dispatch: built the search indexes before serving"
	searchIndexesBackgroundLine    = "dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves"
	searchIndexesWorkerBuildsLine  = "dispatch: search_items is too large to build the search indexes before serving; a worker process builds them in the background while this process serves"
)

// startSearchIndexBuild starts the background build of the search indexes where the boot left it
// to the background (buildSearchIndexesAtBoot), on the process's context, so it stops with the
// server; a build it is in the middle of then runs on in its backend to the index's end
// (store.BuildSearchIndexes). Its retry is api.SearchIndexBuildRetry, or
// DISPATCH_TEST_SEARCH_INDEX_RETRY's under the test hooks. It is a `worker` job: a process of
// another role that left the indexes to the background reads around them until a worker has
// built them.
func (startup *startupState) startSearchIndexBuild() {
	if !startup.searchIndexesInBackground {
		return
	}
	retry := api.SearchIndexBuildRetry
	if startup.boot.SearchIndexRetry > 0 {
		retry = startup.boot.SearchIndexRetry
	}
	// Boot pass with retries.
	startup.runner.startJob(jobSearchIndexBuild, func() { api.RunSearchIndexBuild(startup.ctx, startup.database, retry) })
}

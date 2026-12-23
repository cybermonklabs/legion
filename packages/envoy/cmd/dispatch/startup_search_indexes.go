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
// TOAST and every index it has), on which a step-off boot builds the search indexes before it
// serves, and envoy-dispatch migrate builds them before a step-on deployment's processes start.
// Every database a test, a developer or the browser harness boots on is kilobytes to a few
// megabytes, so each of them serves with search ready from its first request, as when a
// migration built them: on a test's table of 16 kB the ten builds of the bm25 and GIN indexes
// took 1.0 s, most of it each concurrent build's own commits and waits, and on a synthetic table
// of 63 MB at this limit (22,000 items, 23 MB of text) 6.3 s, with the runner's build settings on
// PostgreSQL 18.6 and pg_textsearch 1.5.1. A deployment holds far more: at production's 3.84 GB of
// text the builds took 18 min 22 s on a fast host and over an hour on production under its load
// (store's searchIndexes says what each took), past the 10 minutes pulumi-kubernetes waits for the
// app Deployment's rollout, and a bm25 build cannot be stopped once it scans. Past this size the
// boot and migrate leave them to a background task of a worker process (api.RunSearchIndexBuild),
// and a search of the present reads around the ones not built yet meanwhile (api's searchIndexesMissing).
const searchIndexSyncLimit = 64 << 20

// searchIndexLines are the lines of buildSearchIndexesWhereSmall that each caller words for
// itself: the INFO lines on the search indexes it found missing, built, and left to the background
// task past searchIndexSyncLimit, and the ERROR lines of a read of whether they are built, of a
// read of search_items' size and of a build that failed, after which it leaves them to the
// background task too.
type searchIndexLines struct{ built, background, readFailed, sizeFailed, buildFailed string }

// buildSearchIndexesWhereSmall builds the search indexes where search_items is small and answers
// whether it left them to the background task of a worker process (api.RunSearchIndexBuild). A
// step-off boot runs it after its migrations (buildSearchIndexesAtBoot) and envoy-dispatch migrate
// after its release passes (migrateRelease), each with lines of its own. Where every index is
// built already, as on every run after the first, it answers false and builds nothing. Where
// search_items is larger than searchIndexSyncLimit, or forceBackground says to read it so (the
// test hook DISPATCH_TEST_SEARCH_INDEX_BACKGROUND), it answers true, logging lines.background with
// the size. Otherwise it builds them here (store.BuildSearchIndexes), logging lines.built, and
// while another session holds the build's key, which on so small a table is another process
// building them at the same time, it tries again after a pause until the key is granted and finds
// them built, with the pauses of the migration runner's poll for its key (store.KeyPollFirstPause,
// store.NextKeyPollPause). A read or a build that fails leaves them to the background task, logged
// at ERROR (lines.readFailed, lines.sizeFailed or lines.buildFailed), rather than stop the boot or
// fail migrate: everything serves without them, and a search of the present reads around the
// indexes not yet built (store.MissingSearchIndexes, api's searchIndexesMissing).
func buildSearchIndexesWhereSmall(ctx context.Context, database *store.Store, forceBackground bool, lines searchIndexLines) bool {
	ready, err := database.SearchIndexesReady(ctx)
	if err != nil {
		slog.Error(lines.readFailed, "error", err)
		return true
	}
	if ready {
		return false
	}
	size, err := database.SearchItemsSize(ctx)
	if err != nil {
		slog.Error(lines.sizeFailed, "error", err)
		return true
	}
	if forceBackground || size > searchIndexSyncLimit {
		slog.Info(lines.background, "search_items_bytes", size, "limit_bytes", searchIndexSyncLimit, "test_hook", forceBackground)
		return true
	}
	started := time.Now()
	pause := store.KeyPollFirstPause
	waited := false
	for {
		built, err := database.BuildSearchIndexes(ctx)
		if err == nil {
			slog.Info(lines.built, "built", len(built), "search_items_bytes", size, "took", time.Since(started).String())
			return false
		}
		if !errors.Is(err, store.ErrSearchIndexBuildHeld) {
			slog.Error(lines.buildFailed, "error", err, "built", built)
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

// buildSearchIndexesAtBoot runs after a step-off boot's migrations and answers whether the search
// indexes are left to the background task, which startStoreLoops then starts
// (buildSearchIndexesWhereSmall, with the boot's lines). A step-on boot does not call it: it
// runs no migration and builds no search index before it is ready, envoy-dispatch migrate builds
// them where search_items is small, and the process starts the background task once it is ready
// (startSearchIndexBuildOnceReady). Where runner's roles do not run that task
// (jobSearchIndexBuild), each line that leaves the indexes to the background names a worker
// process as their builder.
func buildSearchIndexesAtBoot(ctx context.Context, database *store.Store, runner *jobRunner, forceBackground bool) bool {
	lines := searchIndexLines{
		built: searchIndexesBeforeServingLine, background: searchIndexesBackgroundLine,
		readFailed: searchIndexesReadFailedLine,
		sizeFailed: searchIndexesSizeFailedLine, buildFailed: searchIndexesBuildFailedLine,
	}
	if !runner.allows(jobSearchIndexBuild) {
		lines.background, lines.readFailed = searchIndexesWorkerBuildsLine, searchIndexesWorkerReadFailedLine
		lines.sizeFailed, lines.buildFailed = searchIndexesWorkerSizeFailedLine, searchIndexesWorkerBuildFailedLine
	}
	return buildSearchIndexesWhereSmall(ctx, database, forceBackground, lines)
}

// The boot's lines on the search indexes it found missing: built before serving, or left to the
// background task of this process or of a worker process; and on a read of search_items' size or
// a build that failed, after which that background task builds them.
const (
	searchIndexesBeforeServingLine     = "dispatch: built the search indexes before serving"
	searchIndexesBackgroundLine        = "dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves"
	searchIndexesWorkerBuildsLine      = "dispatch: search_items is too large to build the search indexes before serving; a worker process builds them in the background while this process serves"
	searchIndexesSizeFailedLine        = "dispatch: reading the size of search_items failed; building the search indexes in the background"
	searchIndexesWorkerSizeFailedLine  = "dispatch: reading the size of search_items failed; a worker process builds the search indexes in the background"
	searchIndexesBuildFailedLine       = "dispatch: building the search indexes before serving failed; building them in the background"
	searchIndexesWorkerBuildFailedLine = "dispatch: building the search indexes before serving failed; a worker process builds them in the background"
	searchIndexesWorkerReadFailedLine  = "dispatch: reading whether the search indexes are built failed; a worker process builds them in the background"
)

// migrate's lines on the search indexes it found missing: built in the step, or left to the
// worker processes, which build them in the background once they are ready
// (startSearchIndexBuildOnceReady); and on a read of whether they are built, a read of
// search_items' size or a build that failed, after which it leaves them to those processes too.
const (
	searchIndexesMigrateBuiltLine       = "dispatch: built the search indexes in the migrate step"
	searchIndexesMigrateBackgroundLine  = "dispatch: search_items is too large to build the search indexes in the migrate step; the worker processes build them in the background once they are ready"
	searchIndexesMigrateReadFailedLine  = "dispatch: reading whether the search indexes are built failed in the migrate step; the worker processes build them in the background once they are ready"
	searchIndexesMigrateSizeFailedLine  = "dispatch: reading the size of search_items in the migrate step failed; the worker processes build the search indexes in the background once they are ready"
	searchIndexesMigrateBuildFailedLine = "dispatch: building the search indexes in the migrate step failed; the worker processes build them in the background once they are ready"
)

// searchIndexesReadFailedLine is the ERROR line a step-off boot (buildSearchIndexesAtBoot) and a
// step-on process once it is ready (startSearchIndexBuildOnceReady) log where a read of whether
// the search indexes are built failed, after which the background task builds them.
const searchIndexesReadFailedLine = "dispatch: reading whether the search indexes are built failed; building them in the background"

// searchIndexesOnceReadyLine is the line a step-on process logs where it finds a search index
// missing or not valid once it is ready, as it starts the background task.
const searchIndexesOnceReadyLine = "dispatch: the search indexes are missing; this process builds them in the background now that it is ready"

// startSearchIndexBuild starts the background build of the search indexes where the boot left it
// to the background (buildSearchIndexesAtBoot), on the process's context, so it stops with the
// server; a build it is in the middle of then runs on in its backend to the index's end
// (store.BuildSearchIndexes). A step-on boot leaves nothing to it, since it builds none before it
// is ready, and starts the task once it is ready instead (startSearchIndexBuildOnceReady). It is a
// `worker` job: a process of another role that left the indexes to the background reads around
// them until a worker has built them.
func (startup *startupState) startSearchIndexBuild() {
	if !startup.searchIndexesInBackground {
		return
	}
	// Boot pass with retries.
	startup.runner.startJob(jobSearchIndexBuild, func() {
		api.RunSearchIndexBuild(startup.ctx, startup.database, startup.searchIndexBuildRetry())
	})
}

// startSearchIndexBuildOnceReady starts a step-on process's background build of the search
// indexes, which serve calls once the readiness gate has opened. A step-on boot builds none before
// it is ready, as it runs no migration: envoy-dispatch migrate builds them where search_items is
// small (migrateRelease), and a build before readiness on a large table would hold the rollout
// past the time a deployment waits for it (searchIndexSyncLimit). So here one read of the catalog
// decides, on a goroutine of its own, so serve waits for no statement: where an index is missing
// or not valid, whatever the table's size, it logs that (searchIndexesOnceReadyLine) and runs
// api.RunSearchIndexBuild on the process's context, as startSearchIndexBuild does. A read that
// fails showed nothing about the indexes, so it is logged only as the boot logs it
// (searchIndexesReadFailedLine), and runs the task too, which builds only the indexes not yet
// valid. Where every index is valid, or the process stops during the read, it runs nothing and
// logs nothing. Only a process whose roles run jobSearchIndexBuild (`worker`) reads or builds.
func (startup *startupState) startSearchIndexBuildOnceReady() {
	// Boot pass with retries.
	startup.runner.startJob(jobSearchIndexBuild, func() {
		ready, err := startup.database.SearchIndexesReady(startup.ctx)
		switch {
		case startup.ctx.Err() != nil:
			return
		case err != nil:
			slog.Error(searchIndexesReadFailedLine, "error", err)
		case ready:
			return
		default:
			slog.Info(searchIndexesOnceReadyLine)
		}
		api.RunSearchIndexBuild(startup.ctx, startup.database, startup.searchIndexBuildRetry())
	})
}

// searchIndexBuildRetry is the background build's wait between tries: api.SearchIndexBuildRetry,
// or DISPATCH_TEST_SEARCH_INDEX_RETRY's under the test hooks.
func (startup *startupState) searchIndexBuildRetry() time.Duration {
	if startup.boot.SearchIndexRetry > 0 {
		return startup.boot.SearchIndexRetry
	}
	return api.SearchIndexBuildRetry
}

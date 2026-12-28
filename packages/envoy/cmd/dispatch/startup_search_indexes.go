package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchIndexLines struct{ built, background, deferred, readFailed, sizeFailed, buildFailed string }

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
	if limit := database.LargeTableBytes(); forceBackground || size > limit {
		slog.Info(lines.background, "search_items_bytes", size, "limit_bytes", limit, "test_hook", forceBackground)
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
		if errors.Is(err, store.ErrIndexBuildDeferred) {
			slog.Info(lines.deferred, "why", err, "built", built)
			return true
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

func buildSearchIndexesAtBoot(ctx context.Context, database *store.Store, runner *jobRunner, forceBackground bool) bool {
	lines := searchIndexLines{
		built: searchIndexesBeforeServingLine, background: searchIndexesBackgroundLine, deferred: searchIndexesDeferredLine,
		readFailed: searchIndexesReadFailedLine,
		sizeFailed: searchIndexesSizeFailedLine, buildFailed: searchIndexesBuildFailedLine,
	}
	if !runner.allows(jobSearchIndexBuild) {
		lines.background, lines.deferred, lines.readFailed = searchIndexesWorkerBuildsLine, searchIndexesWorkerDeferredLine, searchIndexesWorkerReadFailedLine
		lines.sizeFailed, lines.buildFailed = searchIndexesWorkerSizeFailedLine, searchIndexesWorkerBuildFailedLine
	}
	inBackground := buildSearchIndexesWhereSmall(ctx, database, forceBackground, lines)
	if !inBackground {
		endSearchMove(ctx, database)
	}
	return inBackground
}

const (
	searchIndexesBeforeServingLine     = "dispatch: built the search indexes before serving"
	searchIndexesBackgroundLine        = "dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves"
	searchIndexesWorkerBuildsLine      = "dispatch: search_items is too large to build the search indexes before serving; a worker process builds them in the background while this process serves"
	searchIndexesDeferredLine          = "dispatch: another session builds a partial or expression index, which the search index builds would wait behind; building them in the background while this process serves"
	searchIndexesWorkerDeferredLine    = "dispatch: another session builds a partial or expression index, which the search index builds would wait behind; a worker process builds them in the background while this process serves"
	searchIndexesSizeFailedLine        = "dispatch: reading the size of search_items failed; building the search indexes in the background"
	searchIndexesWorkerSizeFailedLine  = "dispatch: reading the size of search_items failed; a worker process builds the search indexes in the background"
	searchIndexesBuildFailedLine       = "dispatch: building the search indexes before serving failed; building them in the background"
	searchIndexesWorkerBuildFailedLine = "dispatch: building the search indexes before serving failed; a worker process builds them in the background"
	searchIndexesWorkerReadFailedLine  = "dispatch: reading whether the search indexes are built failed; a worker process builds them in the background"
)

const (
	searchIndexesMigrateBuiltLine       = "dispatch: built the search indexes in the migrate step"
	searchIndexesMigrateBackgroundLine  = "dispatch: search_items is too large to build the search indexes in the migrate step; the worker processes build them in the background once they are ready"
	searchIndexesMigrateDeferredLine    = "dispatch: another session builds a partial or expression index, which the search index builds would wait behind; the worker processes build them in the background once they are ready"
	searchIndexesMigrateReadFailedLine  = "dispatch: reading whether the search indexes are built failed in the migrate step; the worker processes build them in the background once they are ready"
	searchIndexesMigrateSizeFailedLine  = "dispatch: reading the size of search_items in the migrate step failed; the worker processes build the search indexes in the background once they are ready"
	searchIndexesMigrateBuildFailedLine = "dispatch: building the search indexes in the migrate step failed; the worker processes build them in the background once they are ready"
)

const searchIndexesReadFailedLine = "dispatch: reading whether the search indexes are built failed; building them in the background"

const searchIndexesOnceReadyLine = "dispatch: the search indexes are missing; this process builds them in the background now that it is ready"

func (startup *startupState) startSearchIndexBuild() {
	if !startup.searchIndexesInBackground {
		return
	}
	startup.runner.startJob(jobSearchIndexBuild, startup.buildSearchIndexesInBackground)
}

func (startup *startupState) startSearchIndexBuildOnceReady() {
	startup.runner.startJob(jobSearchIndexBuild, func() {
		ready, err := startup.database.SearchIndexesReady(startup.ctx)
		switch {
		case startup.ctx.Err() != nil:
			return
		case err != nil:
			slog.Error(searchIndexesReadFailedLine, "error", err)
		case ready:
			endSearchMove(startup.ctx, startup.database)
			return
		default:
			slog.Info(searchIndexesOnceReadyLine)
		}
		startup.buildSearchIndexesInBackground()
	})
}

func (startup *startupState) buildSearchIndexesInBackground() {
	api.RunSearchIndexBuild(startup.ctx, startup.database, startup.searchIndexBuildRetry())
	endSearchMove(startup.ctx, startup.database)
}

func (startup *startupState) searchIndexBuildRetry() time.Duration {
	if startup.boot.SearchIndexRetry > 0 {
		return startup.boot.SearchIndexRetry
	}
	return api.SearchIndexBuildRetry
}

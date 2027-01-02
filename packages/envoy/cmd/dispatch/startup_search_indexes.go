package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchIndexLines struct{ built, background, deferred, readFailed, sizeFailed, buildFailed string }

func buildSearchIndexesWhereSmall(ctx context.Context, database *store.Store, boot bootConfig, lines searchIndexLines) bool {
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
	if limit := database.LargeTableBytes(); boot.forcesSearchIndexBackground() || size > limit {
		slog.Info(lines.background, "search_items_bytes", size, "limit_bytes", limit)
		return true
	}
	started := time.Now()
	built, err := database.BuildSearchIndexesInStep(ctx)
	switch {
	case err == nil:
		slog.Info(lines.built, "built", len(built), "search_items_bytes", size, "took", time.Since(started).String())
		return false
	case errors.Is(err, store.ErrIndexBuildGaveWay):
		slog.Info(searchIndexesGaveWayLine, "why", err, "built", built)
	case errors.Is(err, store.ErrIndexBuildDeferred), errors.Is(err, store.ErrSearchIndexBuildHeld):
		slog.Info(lines.deferred, "why", err, "built", built)
	default:
		slog.Error(lines.buildFailed, "error", err, "built", built)
	}
	return true
}

const (
	searchIndexesMigrateBuiltLine       = "dispatch: built the search indexes in the migrate step"
	searchIndexesMigrateBackgroundLine  = "dispatch: search_items is too large to build the search indexes in the migrate step; the worker processes build them in the background once they are ready"
	searchIndexesMigrateDeferredLine    = "dispatch: the search index builds would wait; the worker processes build them in the background once they are ready"
	searchIndexesMigrateReadFailedLine  = "dispatch: reading whether the search indexes are built failed in the migrate step; the worker processes build them in the background once they are ready"
	searchIndexesMigrateSizeFailedLine  = "dispatch: reading the size of search_items in the migrate step failed; the worker processes build the search indexes in the background once they are ready"
	searchIndexesMigrateBuildFailedLine = "dispatch: building the search indexes in the migrate step failed; the worker processes build them in the background once they are ready"
)

const searchIndexesReadFailedLine = "dispatch: reading whether the search indexes are built failed; building them in the background"

const searchIndexesGaveWayLine = "dispatch: the search index build gave way to a migration run; the search indexes are built in the background"

const searchIndexesOnceReadyLine = "dispatch: a search index or its statistics are missing; this process makes them in the background now that it is ready"

func (startup *startupState) startSearchIndexBuildOnceReady() {
	startup.runner.startJob(jobSearchIndexBuild, func() {
		ready, err := startup.database.SearchIndexesReady(startup.ctx)
		switch {
		case startup.ctx.Err() != nil:
			return
		case err != nil:
			slog.Error(searchIndexesReadFailedLine, "error", err)
		case ready:
			search.ClearSearchIndexFirstTries(startup.ctx, slog.Default(), startup.database)
			return
		default:
			slog.Info(searchIndexesOnceReadyLine)
		}
		search.RunSearchIndexBuild(startup.ctx, startup.database, startup.searchIndexBuildRetry())
	})
}

func (startup *startupState) searchIndexBuildRetry() time.Duration {
	return cmp.Or(startup.boot.SearchIndexRetry, search.SearchIndexBuildRetry)
}

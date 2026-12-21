package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunMeaningVectorIndexBuild keeps discovering partitions, including projects created after the fill.
func RunMeaningVectorIndexBuild(ctx context.Context, database *store.Store) {
	c := clock.Real()
	for ctx.Err() == nil {
		runMeaningVectorIndexPass(ctx, database)
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

// runMeaningVectorIndexPass ensures each project's partition and builds the graphs not yet built
// (store.BuildMeaningVectorIndexes). A pass another process held off
// (store.ErrMeaningVectorIndexBuildHeld) logs nothing, and one that waited for another session's
// build of a partial or expression index, whose table scan the graph build's own last wait would
// wait for (store.ErrIndexBuildDeferred), is logged at INFO; the next pass builds what it left.
func runMeaningVectorIndexPass(ctx context.Context, database *store.Store) {
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: meaning vector partition maintenance failed", "error", err)
	}
	built, err := database.BuildMeaningVectorIndexes(ctx)
	switch {
	case err == nil, ctx.Err() != nil, errors.Is(err, store.ErrMeaningVectorIndexBuildHeld):
	case errors.Is(err, store.ErrIndexBuildDeferred):
		slog.Info(meaningVectorIndexBuildDeferredLine, "why", err, "built", built)
	default:
		slog.Error("dispatch: meaning vector index build failed", "error", err, "built", built)
	}
}

// meaningVectorIndexBuildDeferredLine is what a pass that waited for another session's partial or
// expression index build writes.
const meaningVectorIndexBuildDeferredLine = "dispatch: the meaning vector index build waits for another session's build of a partial or expression index; trying again at the next pass"

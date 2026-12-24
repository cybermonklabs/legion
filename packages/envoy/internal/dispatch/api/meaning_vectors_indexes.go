package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RunMeaningVectorIndexBuild(ctx context.Context, database *store.Store) {
	c := clock.Real()
	for ctx.Err() == nil {
		runMeaningVectorIndexPass(ctx, database)
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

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

const meaningVectorIndexBuildDeferredLine = "dispatch: the meaning vector index build waits for another session's build of a partial or expression index; trying again at the next pass"

package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrMeaningVectorIndexBuildHeld) {
		slog.Error("dispatch: meaning vector index build failed", "error", err, "built", built)
	}
}

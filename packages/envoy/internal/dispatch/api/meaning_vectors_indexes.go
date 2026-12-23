package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunMeaningVectorIndexBuild keeps discovering partitions, including projects created after the
// fill, and builds their graphs within budget (store.GraphBuildBudget).
func RunMeaningVectorIndexBuild(ctx context.Context, database *store.Store, budget store.GraphBuildBudget) {
	c := clock.Real()
	for ctx.Err() == nil {
		runMeaningVectorIndexPass(ctx, database, budget)
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

func runMeaningVectorIndexPass(ctx context.Context, database *store.Store, budget store.GraphBuildBudget) {
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: meaning vector partition maintenance failed", "error", err)
	}
	built, err := database.BuildMeaningVectorIndexes(ctx, budget)
	if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrMeaningVectorIndexBuildHeld) {
		slog.Error("dispatch: meaning vector index build failed", "error", err, "built", built)
	}
}

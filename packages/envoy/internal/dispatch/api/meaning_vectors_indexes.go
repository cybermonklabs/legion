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
		built, err := database.BuildMeaningVectorIndexes(ctx)
		if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrMeaningVectorIndexBuildHeld) {
			slog.Error("dispatch: meaning vector index build failed", "error", err, "built", built)
		}
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

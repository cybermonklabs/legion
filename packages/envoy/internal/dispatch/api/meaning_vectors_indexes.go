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
		runMeaningVectorIndexPass(ctx, database, store.MovedCommentVectorExactWindows)
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

// runMeaningVectorIndexPass gives each project its partitions first, of moved_comment_vectors and
// of meaning_vectors, so a project made since the last pass has them before an index is built, then
// builds meaning_vectors' graphs and the moved posts' indexes over bound (runMovedCommentVectorPass).
func runMeaningVectorIndexPass(ctx context.Context, database *store.Store, bound int) {
	if err := database.EnsureMovedCommentVectorPartitions(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: moved comment vector partition maintenance failed", "error", err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: meaning vector partition maintenance failed", "error", err)
	}
	built, err := database.BuildMeaningVectorIndexes(ctx)
	if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrMeaningVectorIndexBuildHeld) {
		slog.Error("dispatch: meaning vector index build failed", "error", err, "built", built)
	}
	runMovedCommentVectorPass(ctx, database, bound)
}

// runMovedCommentVectorPass builds the index of each partition of moved_comment_vectors whose
// project holds more than bound copies (store.BuildMovedCommentVectorIndexes), then settles the
// vector copy's done record while it is unset (store.SettleMovedEmbeddingsCopy), so an index a
// build made valid after its process ended still sets done. bound is the search's bound of an
// exact read, which the test servers set lower (testServerOptions' movedVectorExactBound).
func runMovedCommentVectorPass(ctx context.Context, database *store.Store, bound int) {
	built, err := database.BuildMovedCommentVectorIndexes(ctx, bound)
	if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrMeaningVectorIndexBuildHeld) {
		slog.Error("dispatch: moved comment vector index build failed", "error", err, "built", built)
	}
	if _, err := store.SettleMovedEmbeddingsCopy(ctx, database.Pool, bound); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: settling the copy of the moved posts' windows failed", "error", err)
	}
}

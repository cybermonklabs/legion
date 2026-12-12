package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunMeaningVectorMetadataReconcile repairs recent copy/owner races in bounded, skip-locked passes.
func RunMeaningVectorMetadataReconcile(ctx context.Context, database *store.Store) {
	c := clock.Real()
	for ctx.Err() == nil {
		updated, err := database.ReconcileRecentMeaningVectorMetadata(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("dispatch: meaning vector metadata reconciliation failed", "error", err)
		} else if updated > 0 {
			slog.Info("dispatch: reconciled meaning vector metadata", "rows", updated)
		}
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

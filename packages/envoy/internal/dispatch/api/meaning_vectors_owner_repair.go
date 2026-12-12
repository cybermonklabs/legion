package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	meaningVectorOwnerRepairLease    = "meaning-vector-owner-repair"
	meaningVectorOwnerRepairInterval = time.Minute
	meaningVectorOwnerRepairBatch    = 100
)

// RunMeaningVectorOwnerRepair repairs owner-project changes in bounded batches. Each process
// tries immediately and once a minute thereafter; the lease lets one process serve each period.
func RunMeaningVectorOwnerRepair(ctx context.Context, database *store.Store) {
	// The pass uses short, bounded transactions, so the lease uses the shared pool for the
	// duration of each pass rather than reserving a separate long-lived connection per process.
	runMeaningVectorOwnerRepairOn(ctx, clock.Real(), nil, database.Pool, database.RepairMeaningVectorOwners)
}

func runMeaningVectorOwnerRepairOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases duty.Leases, repair func(context.Context, int) (int, error)) {
	if logger == nil {
		logger = slog.Default()
	}
	duty.RunLeasedOn(ctx, c, logger, leases, meaningVectorOwnerRepairLease, meaningVectorOwnerRepairInterval, duty.TickAtStart, func(ctx context.Context) {
		count, err := repair(ctx, meaningVectorOwnerRepairBatch)
		if err != nil {
			if ctx.Err() == nil {
				if errors.Is(err, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable) {
					logger.Warn("dispatch: meaning vector owner repair failed", "error", err)
				} else {
					logger.Error("dispatch: meaning vector owner repair failed", "error", err)
				}
			}
			return
		}
		if count > 0 {
			logger.Info("dispatch: meaning vector owners repaired", "count", count)
		}
	})
}

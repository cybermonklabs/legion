package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
)

// MaintenanceSweepInterval is how often one process deletes the Idempotency-Keys and spent DPoP
// proofs past their windows and sends the deliveries a process that died left owed. Nothing here
// is in a request's latency budget: a key is read by a repeat long before it is swept, a proof
// record only refuses a replay until its window ends, and an owed delivery is one whose sender
// already died, so a minute of delay costs nothing a caller can see, and a minutes-scale interval
// keeps these statements off any tight loop in production.
const MaintenanceSweepInterval = time.Minute

const maintenanceLease = "suggestion-outcomes"

func RunMaintenanceSweep(
	ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases,
	settleDeliveries func(context.Context) error,
) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases, settleDeliveries)
}

func runMaintenanceSweepOn(
	ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases,
	settleDeliveries func(context.Context) error,
) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		maintenancePass(ctx, pool, settleDeliveries)
	})
}

func maintenancePass(ctx context.Context, pool *store.Pool, settleDeliveries func(context.Context) error) {
	installWriteCountsTriggers(ctx, pool)
	if err := sweepRequestKeys(ctx, pool); err != nil {
		slog.Warn("dispatch: idempotency key sweep failed", "error", err)
	}
	if _, err := dpopreplay.NewDPoPProofs(pool).Sweep(ctx); err != nil {
		slog.Warn("dispatch: DPoP proof sweep failed", "error", err)
	}
	if err := sweepGoingRequests(ctx, pool, nil); err != nil {
		slog.Warn("dispatch: going request sweep failed", "error", err)
	}
	if err := goingrun.Recover(ctx, pool); err != nil {
		slog.Warn("dispatch: command-bar run recovery failed", "error", err)
	}
	if err := goingrun.Sweep(ctx, pool); err != nil {
		slog.Warn("dispatch: command-bar run retention sweep failed", "error", err)
	}
	count, err := store.RepairMeaningVectorOwners(ctx, pool, store.MeaningVectorOwnerRepairBatch)
	if err != nil {
		if ctx.Err() == nil {
			if errors.Is(err, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable) {
				slog.Warn("dispatch: meaning vector owner repair failed", "error", err)
			} else {
				slog.Error("dispatch: meaning vector owner repair failed", "error", err)
			}
		}
	} else if count > 0 {
		slog.Info("dispatch: meaning vector owners repaired", "count", count)
	}
	if err := sweepSearchRecords(ctx, pool); err != nil {
		slog.Warn("dispatch: search record sweep failed", "error", err)
	}
	if _, _, err := store.SweepEmbeddingsWriteCounts(ctx, pool, store.EmbeddingsWriteCountsSweepLimit); err != nil {
		slog.Warn("dispatch: embeddings write counts sweep failed", "error", err)
	}
	if settleDeliveries == nil {
		return
	}
	if err := settleDeliveries(ctx); err != nil {
		slog.Warn("dispatch: delivery sweep failed", "error", err)
	}
}

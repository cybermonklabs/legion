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

// maintenanceLease names the lease one pass of this sweep runs under. The name is the one the
// suggestion outcome sweep carried this work under before it moved here, and it stays so: during
// a rolling deploy the earlier build's pass, which swept the keys and the owed deliveries inside
// its own suggestion pass, and this build's timer still exclude each other on that work, which a
// new name would not.
const maintenanceLease = "suggestion-outcomes"

// RunMaintenanceSweep removes request keys past contracts.IdempotencyKeyTTL (sweepRequestKeys)
// and spent DPoP proofs past their acceptance window (dpopreplay.DPoPProofs.Sweep). It finishes
// expired answer runs with no terminal event, states runs past their TTL gone, and removes
// their rows (sweepGoingRequests). It repairs up to 100 queued meaning-vector owners, and marks the
// document and comment windows that repeat another window of their owner (store.MarkMeaningVectorRepeats).
// It then removes up to searchRecordSweepLimit of the oldest searches past searchRecordRetention
// with their opened hits (sweepSearchRecords), and settles owed delivery attempts nothing can send
// any more (settleDeliveries; the relay sends the others, dispatch://INFRA-7343). A nil callback
// skips that step. It stops when ctx is done.
//
// No commit announces the passage of a deadline or the death of the process holding a delivery,
// so the work needs a timer. The sweeps share one timer and lease connection because a separate
// leased loop for each would need another connection and store.LeasePoolSize has no spare slots.
//
// Each pass runs under maintenanceLease for one interval, so one process sweeps per interval
// however many serve the database and a second process's tick, which falls between the first's
// rather than on it, finds that interval served; leases is required, as it is of every leased
// loop (cmd/dispatch exits at boot if the lease pool cannot be opened). The period is interval
// itself and not MaintenanceSweepInterval: this loop ticks on what its caller asked for. The
// ticks are duty.RunLeasedOn's, a ticker's: the first one interval after the call, then one each
// interval; the first tick a pass overran comes at once with the moment it was due, and only the
// ones after it are dropped. Each pass is maintenancePass. The sweeps fail apart: one's failure is
// logged and the others still run.
func RunMaintenanceSweep(
	ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases,
	settleDeliveries func(context.Context) error,
) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases, settleDeliveries)
}

// runMaintenanceSweepOn is RunMaintenanceSweep with its ticks on c (duty.RunLeasedOn), so a test
// moves a fake to the next tick rather than shortening the interval.
func runMaintenanceSweepOn(
	ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases,
	settleDeliveries func(context.Context) error,
) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		maintenancePass(ctx, pool, settleDeliveries)
	})
}

// maintenancePass is one pass of RunMaintenanceSweep, the work it runs under maintenanceLease at
// each tick: the Idempotency-Key sweep, the DPoP proof sweep, the answer run sweep and the search
// record sweep, in that order, then the owed deliveries' settle where settleDeliveries is not nil.
// Each sweep's failure is logged and the next still runs. A test triggers one pass by calling it,
// rather than running the loop on an interval shortened to bring a tick sooner.
// The meaning-vector owner repair also runs between the answer run and search record sweeps, then
// the repeat pass, then one bounded pass of the stale meaning-vector copy sweep, which costs one read
// once done, and one bounded pass of the sweep of shrink observations past their 30 days.
func maintenancePass(ctx context.Context, pool *store.Pool, settleDeliveries func(context.Context) error) {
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
	if marked, err := store.MarkMeaningVectorRepeats(ctx, pool); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: meaning vector repeat pass failed; a later pass resumes it", "error", err)
		}
	} else if marked > 0 {
		slog.Info("dispatch: meaning vector repeats marked", "owners", marked)
	}
	if deleted, _, err := store.SweepStaleMeaningVectorCopies(ctx, pool); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: stale meaning vector copy sweep failed; a later pass resumes it", "error", err)
		}
	} else if deleted > 0 {
		slog.Info("dispatch: stale meaning vector copies deleted", "count", deleted)
	}
	if deleted, err := store.SweepMeaningVectorShrinkSeen(ctx, pool); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: meaning vector shrink observation sweep failed; a later pass resumes it", "error", err)
		}
	} else if deleted > 0 {
		slog.Info("dispatch: meaning vector shrink observations past their retention deleted", "count", deleted)
	}
	if err := sweepSearchRecords(ctx, pool); err != nil {
		slog.Warn("dispatch: search record sweep failed", "error", err)
	}
	if settleDeliveries == nil {
		return
	}
	if err := settleDeliveries(ctx); err != nil {
		slog.Warn("dispatch: delivery sweep failed", "error", err)
	}
}

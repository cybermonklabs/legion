package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
)

// MaintenanceSweepInterval is how often one process deletes the Idempotency-Keys and spent DPoP
// proofs past their windows, and how often one process settles the deliveries a process that died
// left owed that nothing can send any more (RunDeliveryResume). Nothing here
// is in a request's latency budget: a key is read by a repeat long before it is swept, a proof
// record only refuses a replay until its window ends, and an owed delivery is one whose sender
// already died, so a minute of delay costs nothing a caller can see, and a minutes-scale interval
// keeps these statements off any tight loop in production.
const MaintenanceSweepInterval = time.Minute

const maintenanceSweepBatch = 1000

type sweepCutoff struct {
	clock clock.Clock
	at    time.Time
}

type sweepCutoffKey struct{}

func withSweepCutoff(ctx context.Context, c clock.Clock, interval time.Duration) (context.Context, context.CancelFunc) {
	cutoff := sweepCutoff{clock: c, at: c.Now().Add(interval)}
	return c.WithDeadline(context.WithValue(ctx, sweepCutoffKey{}, cutoff), cutoff.at)
}

func sweepCutoffFrom(ctx context.Context) sweepCutoff {
	cutoff, _ := ctx.Value(sweepCutoffKey{}).(sweepCutoff)
	return cutoff
}

func sweepStopped(ctx context.Context) bool {
	cutoff := sweepCutoffFrom(ctx)
	return ctx.Err() != nil || (cutoff.clock != nil && !cutoff.clock.Now().Before(cutoff.at))
}

var errSweepCutoff = errors.New("the sweep pass reached its cutoff")

func sweepPassError(ctx context.Context, err error) error {
	if !errors.Is(err, errSweepCutoff) && (ctx.Err() == nil || !errors.Is(err, ctx.Err())) {
		return err
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var failed []error
		for _, member := range joined.Unwrap() {
			if failure := sweepPassError(ctx, member); failure != nil {
				failed = append(failed, failure)
			}
		}
		return errors.Join(failed...)
	}
	for wrapped := errors.Unwrap(err); wrapped != nil; wrapped = errors.Unwrap(wrapped) {
		if _, ok := wrapped.(interface{ Unwrap() []error }); ok {
			if sweepPassError(ctx, wrapped) != nil {
				return err
			}
			break
		}
	}
	return nil
}

func deleteSweepBatches(ctx context.Context, pool *store.Pool, sql string, args ...any) error {
	for !sweepStopped(ctx) {
		tag, err := pool.Exec(ctx, sql, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < maintenanceSweepBatch {
			break
		}
	}
	return nil
}

const maintenanceLease = "suggestion-outcomes"

const DeliveryResumeLease = "delivery-resume"

func RunMaintenanceSweep(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases)
}

func runMaintenanceSweepOn(ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := withSweepCutoff(ctx, c, interval)
		defer stop()
		maintenancePass(pass, pool)
	})
}

func maintenancePass(ctx context.Context, pool *store.Pool) {
	installWriteCountsTriggers(ctx, pool)
	if err := sweepPassError(ctx, sweepRequestKeys(ctx, pool)); err != nil {
		slog.Warn("dispatch: idempotency key sweep failed", "error", err)
	}
	if err := sweepPassError(ctx, sweepRequestInvocations(ctx, pool)); err != nil {
		slog.Warn("dispatch: invocation sweep failed", "error", err)
	}
	proofs := dpopreplay.NewDPoPProofs(pool)
	_, err := proofs.Sweep(ctx, func() bool { return sweepStopped(ctx) })
	if err := sweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: DPoP proof sweep failed", "error", err)
	}
	if !sweepStopped(ctx) {
		if err := sweepPassError(ctx, sweepIssueContinuations(ctx, pool)); err != nil {
			slog.Warn("dispatch: issue continuation sweep failed", "error", err)
		}
	}
	if err := sweepPassError(ctx, sweepGoingRequests(ctx, pool, nil)); err != nil {
		slog.Warn("dispatch: going request sweep failed", "error", err)
	}
	if err := sweepPassError(ctx, goingrun.Recover(ctx, pool)); err != nil {
		slog.Warn("dispatch: command-bar run recovery failed", "error", err)
	}
	if err := sweepPassError(ctx, goingrun.Sweep(ctx, pool)); err != nil {
		slog.Warn("dispatch: command-bar run retention sweep failed", "error", err)
	}
	if !sweepStopped(ctx) {
		count, err := store.RepairMeaningVectorOwners(ctx, pool, store.MeaningVectorOwnerRepairBatch)
		if err := sweepPassError(ctx, err); err != nil {
			if errors.Is(err, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable) && store.ReadSQLState(err).PgError() == nil {
				slog.Warn("dispatch: meaning vector owner repair failed", "error", err)
			} else {
				slog.Error("dispatch: meaning vector owner repair failed", "error", err)
			}
		} else if count > 0 {
			slog.Info("dispatch: meaning vector owners repaired", "count", count)
		}
	}
	if err := sweepPassError(ctx, sweepSearchRecords(ctx, pool)); err != nil {
		slog.Warn("dispatch: search record sweep failed", "error", err)
	}
	_, _, err = store.SweepEmbeddingsWriteCounts(ctx, pool, store.EmbeddingsWriteCountsSweepLimit)
	if err := sweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: embeddings write counts sweep failed", "error", err)
	}
	deleteUnlistedRecipients(ctx, pool)
}

func RunDeliveryResume(ctx context.Context, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	runDeliveryResumeOn(ctx, clock.Real(), interval, leases, settle)
}

func runDeliveryResumeOn(ctx context.Context, c clock.Clock, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	duty.RunLeasedOn(ctx, c, nil, leases, DeliveryResumeLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := withSweepCutoff(ctx, c, interval)
		defer stop()
		if err := sweepPassError(pass, settle(pass)); err != nil {
			slog.Warn("dispatch: delivery sweep failed", "error", err)
		}
	})
}

func deleteUnlistedRecipients(ctx context.Context, pool *store.Pool) {
	// A write's recipients answer reads the mark and the rows only when an Idempotency-Key replays
	// it. A key answers for IdempotencyKeyTTL from its row, which is made before its write, but for a
	// checked admission's (requestKeyExpired), whose answer then looks the recipients up.
	deleted, err := store.DeleteUnlistedRecipients(ctx, pool, time.Now().Add(-contracts.IdempotencyKeyTTL-time.Hour), func() bool { return sweepStopped(ctx) })
	if err := sweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: the deletion of the recipients' rows no answers read lists failed", "error", err)
	}
	if deleted > 0 {
		slog.Info("dispatch: deleted the recipients' rows no answers read lists", "rows", deleted)
	}
}

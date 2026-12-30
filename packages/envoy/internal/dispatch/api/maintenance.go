package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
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

// RunMaintenanceSweep runs maintenancePass, and the spec query heads' pass (specHeadsPass) for a
// process that serves commit, every interval under the maintenance lease until ctx ends.
func RunMaintenanceSweep(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases, commit string) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases, commit)
}

func runMaintenanceSweepOn(ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases, commit string) {
	heads := &specHeadsPass{pool: pool, commit: commit, interval: interval, now: c.Now}
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := withSweepCutoff(ctx, c, interval)
		defer stop()
		maintenancePass(pass, pool)
		heads.run(pass)
	})
}

// specHeadsPass runs specquery.Reconcile once while every live process serves commit, and again
// once this process has seen a process of another build, or has not run the pass for a period:
// done lives in this process alone, and only the process that wins a period's lease reads the
// fleet, so a period another process ran may have held a process of another build that this one
// never saw. A gap of more than half a period beyond the period between two of its runs says it
// missed one: the ticks of the lease fall a period apart.
type specHeadsPass struct {
	pool     *store.Pool
	commit   string
	interval time.Duration
	now      func() time.Time
	done     bool
	last     time.Time
}

func (p *specHeadsPass) run(ctx context.Context) {
	at := p.now()
	if !p.last.IsZero() && at.Sub(p.last) > p.interval+p.interval/2 {
		p.done = false
	}
	p.last = at
	if sweepStopped(ctx) {
		return
	}
	uniform, err := processes.EveryLiveServes(ctx, p.pool, p.commit)
	if err != nil {
		if err := sweepPassError(ctx, err); err != nil {
			slog.Warn("dispatch: read whether every server process serves this build", "error", err)
		}
		return
	}
	if !uniform {
		p.done = false
		return
	}
	if p.done {
		return
	}
	reconciled, err := specquery.Reconcile(ctx, p.pool)
	if len(reconciled) > 0 {
		slog.Info("dispatch: spec query heads reconciled", "issues", reconciled)
	}
	if err != nil {
		if err := sweepPassError(ctx, err); err != nil {
			slog.Warn("dispatch: spec query head reconcile failed", "error", err)
		}
		return
	}
	p.done = true
}

func maintenancePass(ctx context.Context, pool *store.Pool) {
	installWriteCountsTriggers(ctx, pool)
	if err := sweepPassError(ctx, sweepRequestKeys(ctx, pool)); err != nil {
		slog.Warn("dispatch: idempotency key sweep failed", "error", err)
	}
	proofs := dpopreplay.NewDPoPProofs(pool)
	_, err := proofs.Sweep(ctx, func() bool { return sweepStopped(ctx) })
	if err := sweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: DPoP proof sweep failed", "error", err)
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
			if errors.Is(err, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable) {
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

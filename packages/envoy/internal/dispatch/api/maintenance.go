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
// proofs past their windows, and how often one process settles the deliveries a process that died
// left owed that nothing can send any more (RunDeliveryResume). Nothing here
// is in a request's latency budget: a key is read by a repeat long before it is swept, a proof
// record only refuses a replay until its window ends, and an owed delivery is one whose sender
// already died, so a minute of delay costs nothing a caller can see, and a minutes-scale interval
// keeps these statements off any tight loop in production.
const MaintenanceSweepInterval = time.Minute

const maintenanceSweepBatch = 1000

// sweepCutoff is one pass's stop time on the loop's clock. The deadline context wakes blocked
// reads and feeders; checking the clock also lets a pass refuse work the moment the cutoff is
// reached, without waiting for the deadline's cancellation to be delivered.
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

// sweepPassError drops only the pass's own stop, not a statement failure that happened to be
// reported at the same time. The stop is errSweepCutoff, or the context's error once the context
// has ended. An error that holds no stop is answered as it is. A joined error (one whose Unwrap
// answers []error, as errors.Join's does) is judged member by member, and so is each join inside
// it, since eachGoingRun joins its runs' failures with the context's error and sweepGoingRequests
// joins its two steps' errors: it answers the join of the members that are no stop, or nil where
// none is left. A wrap of one error whose chain reaches a join that leaves a failure is answered
// whole, the stop's text in it, since the wrap's own text cannot be put around that failure alone
// and the failure must not be dropped. Any other error that holds a stop answers nil.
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

// deleteSweepBatches executes a bounded delete until it finds a short batch or the pass ends.
// Each batch commits on its own.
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

// maintenanceLease names only the maintenance pass, its four sweeps and the meaning-vector owner
// repair, which stop starting statements one interval after their pass begins. It keeps the old
// name so a rolling release still excludes an earlier build's suggestion pass that swept keys
// under the same lease. Delivery resume uses its own lease.
const maintenanceLease = "suggestion-outcomes"

// DeliveryResumeLease names the lease each pass of the delivery resume runs under
// (RunDeliveryResume).
const DeliveryResumeLease = "delivery-resume"

// RunMaintenanceSweep removes request keys past contracts.IdempotencyKeyTTL (sweepRequestKeys)
// and spent DPoP proofs past their acceptance window (dpopreplay.DPoPProofs.Sweep). It finishes
// expired answer runs with no terminal event, states runs past their TTL gone, and removes
// their rows (sweepGoingRequests). It repairs up to 100 queued meaning-vector owners.
// It then removes up to searchRecordSweepLimit of the oldest searches past searchRecordRetention
// with their opened hits (sweepSearchRecords). It starts no statement one interval after a pass
// begins and stops when ctx ends. Each delete removes at most 1,000 rows from its table and
// commits on its own.
//
// No commit announces the passage of a deadline, so the work needs a timer. The sweeps share one
// timer and lease connection because a separate leased loop for each would need another
// connection and store.LeasePoolSize has no spare slots.
//
// Each pass runs under maintenanceLease and records the tick's period, so one process sweeps
// per interval however many serve the database. Another process's tick within that period
// finds it served. The lease pool is required, as it is for every leased loop. The period is
// the interval the caller supplied, not necessarily MaintenanceSweepInterval. The ticks are
// duty.RunLeasedOn's, a ticker's: the first one interval after the call, then one each
// interval; the first tick a pass overran comes at once with the moment it was due, and only the
// ones after it are dropped. Each pass is maintenancePass. The sweeps fail apart: one's failure is
// logged and the others still run.
func RunMaintenanceSweep(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases)
}

// runMaintenanceSweepOn is RunMaintenanceSweep with its ticks on c (duty.RunLeasedOn), so a test
// moves a fake to the next tick rather than shortening the interval.
func runMaintenanceSweepOn(ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := withSweepCutoff(ctx, c, interval)
		defer stop()
		maintenancePass(pass, pool)
	})
}

// maintenancePass is one pass of RunMaintenanceSweep, the work it runs under maintenanceLease at
// each tick: the Idempotency-Key sweep, the DPoP proof sweep, the answer run sweep, the
// command-bar run recovery and retention sweep, the meaning-vector owner repair and the search
// record sweep, in that order.
// Each sweep's failure is logged and the next still runs. A test triggers one pass by calling it,
// rather than running the loop on an interval shortened to bring a tick sooner.
func maintenancePass(ctx context.Context, pool *store.Pool) {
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
}

// RunDeliveryResume runs settle, the delivery sweep's pass (settleOwedDeliveries), under
// DeliveryResumeLease, apart from the maintenance pass's lease, so one process settles per
// interval however many serve the database. The pass settles the owed attempts nothing can send
// and the side questions nothing sends any more, and sends the side questions still owed; it
// sends no delivery attempt, since the outbox's relay sends each owed one once. A pass stops
// starting reads, settlements and sends one interval after it begins (withSweepCutoff), and keeps
// the lease until the side questions it handed out are sent: at most the interval plus the
// listener client's five seconds (dispatchenvoy.CallWindow).
func RunDeliveryResume(ctx context.Context, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	runDeliveryResumeOn(ctx, clock.Real(), interval, leases, settle)
}

// runDeliveryResumeOn is RunDeliveryResume with its ticks on c (duty.RunLeasedOn), so a test
// moves a fake to the next tick rather than shortening the interval.
func runDeliveryResumeOn(ctx context.Context, c clock.Clock, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	duty.RunLeasedOn(ctx, c, nil, leases, DeliveryResumeLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := withSweepCutoff(ctx, c, interval)
		defer stop()
		if err := sweepPassError(pass, settle(pass)); err != nil {
			slog.Warn("dispatch: delivery sweep failed", "error", err)
		}
	})
}

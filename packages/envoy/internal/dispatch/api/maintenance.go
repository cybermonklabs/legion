package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// a rolling deploy an earlier build that swept the keys inside its own suggestion pass and this
// build's timer still exclude each other on that work, which a new name would not.
const maintenanceLease = "suggestion-outcomes"

// RunMaintenanceSweep deletes every Idempotency-Key past its window (sweepRequestKeys) and every
// spent DPoP proof past its acceptance window (store.DPoPProofs.Sweep), ends every answer run
// past its window that stored no terminal event and deletes every run past its TTL
// (sweepGoingRequests), deletes the oldest search records past their 90 days with their opened
// hits, at most 1,000 a pass (sweepSearchRecords). It stops when ctx is done.
//
// It is a timer and not a woken loop (duty.RunWoken), the shape every other sweep of this server
// took, because no commit announces any of its work: a key and a proof record pass their windows
// by the clock alone, as do an answer run's ends_at and a search record's 90 days.
// They share one loop rather than taking one each: a loop of its own would need a lease
// connection of its own (store.LeasePoolSize, whose headroom is zero) for statements that cost
// milliseconds.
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
func RunMaintenanceSweep(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases)
}

// runMaintenanceSweepOn is RunMaintenanceSweep with its ticks on c (duty.RunLeasedOn), so a test
// moves a fake to the next tick rather than shortening the interval.
func runMaintenanceSweepOn(ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		maintenancePass(ctx, pool)
	})
}

// maintenancePass is one pass of RunMaintenanceSweep, the work it runs under maintenanceLease at
// each tick: the Idempotency-Key sweep, the DPoP proof sweep, the answer run sweep and the search
// record sweep, in that order.
// Each sweep's failure is logged and the next still runs. A test triggers one pass by calling it,
// rather than running the loop on an interval shortened to bring a tick sooner.
func maintenancePass(ctx context.Context, pool *store.Pool) {
	if err := sweepRequestKeys(ctx, pool); err != nil {
		slog.Warn("dispatch: idempotency key sweep failed", "error", err)
	}
	if _, err := store.NewDPoPProofs(pool).Sweep(ctx); err != nil {
		slog.Warn("dispatch: DPoP proof sweep failed", "error", err)
	}
	if err := sweepGoingRequests(ctx, pool, nil); err != nil {
		slog.Warn("dispatch: going request sweep failed", "error", err)
	}
	if err := sweepSearchRecords(ctx, pool); err != nil {
		slog.Warn("dispatch: search record sweep failed", "error", err)
	}
}

// RunDeliveryResume sends the deliveries a process that died left owed. Its lease is
// separate from the maintenance sweep's, so a send cannot hold those sweeps back.
// The resume callback owns the database work; the loop itself takes only the lease.
func RunDeliveryResume(ctx context.Context, _ *store.Pool, interval time.Duration, leases duty.Leases, resume func(context.Context) error) {
	runDeliveryResumeOn(ctx, clock.Real(), interval, leases, resume)
}

func runDeliveryResumeOn(ctx context.Context, c clock.Clock, interval time.Duration, leases duty.Leases, resume func(context.Context) error) {
	duty.RunLeasedOn(ctx, c, nil, leases, "delivery-resume", interval, duty.TickAfterInterval, func(ctx context.Context) {
		if err := resume(ctx); err != nil {
			slog.Warn("dispatch: delivery sweep failed", "error", err)
		}
	})
}

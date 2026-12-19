package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The bounds of a replica under DISPATCH_CI_LOOPS=intake (ciLoopsHold).
const (
	// stoppedMarkerInterval is how often the replica writes the stopped marker again while it holds
	// the three locks: the bucket's keys expire 72 hours after their last write, and a marker a
	// live replica keeps must never be one of them.
	stoppedMarkerInterval = 10 * time.Minute
	// ciLoopsRetry is how long a replica that did not take all three locks waits before it tries
	// again: an earlier replica's pass ends within its loop's interval, and a holder that dies
	// takes its locks with its sessions.
	ciLoopsRetry = 5 * time.Second
	// ciLoopsRegistryCheck is how often a replica that holds the locks reads the registry for a
	// live process that runs the loops, until it reads none and writes the marker.
	ciLoopsRegistryCheck = 2 * time.Second
)

// ciLoopLocks is the three CI loops' locks, in the one order a replica under
// DISPATCH_CI_LOOPS=intake takes them: the CI reconcile pass's, the CI verify loop's and the
// webhook redelivery sweep's.
var ciLoopLocks = [3]string{cireconcile.Lease, cireconcile.VerifyLease, redeliver.Lease}

// ciLoopsHold is what a replica under DISPATCH_CI_LOOPS=intake runs in place of the three CI loops
// (R11 of the hand-over to the intake processor).
//
// It takes the loops' three session advisory locks, duty's two-key leases, each on the connection
// of the reservation its loop holds in every configuration (startupState.reserveLeases: "CI
// reconcile", "CI verify" and "webhook redelivery"), so the process takes no connection it did not
// before and the lease pool's callers stay those LeaseCallers.Complete counted. It takes them all
// three or none, in ciLoopLocks' order: each is taken inside the pass of the one before it
// (duty.Exclusive with no period), so where one is held elsewhere the ones it took are given back
// as their passes return, and it tries again after ciLoopsRetry. Of two such replicas one holds
// all three. It holds them for as long as it runs, so a replica of an earlier build, which runs the
// loops, finds each held and skips its passes; a replica that dies takes them with its sessions.
//
// While it holds them it runs, under those locks and never taking them again on another
// connection, which would wait for ever on its own session's lock:
//   - the CI reconcile pass on its interval, gated by the processor's coverage (reconciler.Covered):
//     the heads of each repository the processor does not cover, written through the fallback
//     writer, which marks each write and delete `Envoy-Writer: dispatch-fallback`, and the repair of
//     missed CI-results runs, which writes Dispatch's own spec-check results;
//   - the CI verify loop, with no lease of its own (reconciler.VerifyLeases is nil), answering the
//     requests of each repository the processor does not cover;
//   - the stopped marker: once the registry shows no live process that runs the loops
//     (processes.CILoopRunners) and this process is registered, it writes the key stopped of
//     envoy_webhook_redelivery, and again every markerInterval while it holds the locks.
//
// It runs no redelivery sweep at all: the processor's App-hook sweep takes that over.
type ciLoopsHold struct {
	// leases is each lock's reservation, in ciLoopLocks' order.
	leases [3]duty.Leases
	// pool reads the registry.
	pool *store.Pool
	// instance is this process's registry id, "" until it is registered.
	instance func() string
	// writeMarker writes the stopped marker as replica's, at, and answers its revision; nil where
	// the process has no NATS, which writes none.
	writeMarker func(ctx context.Context, replica string, at time.Time) (uint64, error)
	// reconciler is the CI reconcile pass and verify loop gated by coverage, nil without the App.
	reconciler *cireconcile.Reconciler
	// reconcileInterval is the pass's period, and reconcileAtStart whether its first tick is at
	// once.
	reconcileInterval time.Duration
	reconcileAtStart  bool
	// markerInterval is how often the marker is written again.
	markerInterval time.Duration
	logger         *slog.Logger
}

// run holds the locks, and takes them again when it lost or never took them, until ctx ends.
func (h *ciLoopsHold) run(ctx context.Context) {
	// Each duty line of a hold names the setting, so a reader of the log tells the hold's lines
	// from a loop's pass under the same lease.
	locks := h.logger.With("ci_loops", processes.CILoopsIntake)
	for {
		h.take(ctx, locks, 0)
		select {
		case <-ctx.Done():
			return
		case <-time.After(ciLoopsRetry):
		}
	}
}

// take takes lock i and, holding it, the ones after it; holding the last it runs held.
func (h *ciLoopsHold) take(ctx context.Context, locks *slog.Logger, i int) {
	if i == len(ciLoopLocks) {
		h.held(ctx)
		return
	}
	duty.Exclusive(ctx, locks, h.leases[i], ciLoopLocks[i], time.Time{}, 0, func(ctx context.Context) {
		h.take(ctx, locks, i+1)
	})
}

// held runs what a replica that holds the three locks runs (ciLoopsHold), until ctx ends, and
// returns only once each of it has stopped, so no fallback write outlives the locks.
func (h *ciLoopsHold) held(ctx context.Context) {
	h.logger.Info("dispatch: holding the three CI loops' locks under DISPATCH_CI_LOOPS=intake; this replica runs none of the loops for the repositories the intake processor covers",
		"locks", ciLoopLocks[:])
	var running sync.WaitGroup
	if h.reconciler != nil {
		running.Go(func() { h.passes(ctx) })
		running.Go(func() {
			// The first verify pass waits out the processor's answer to the first coverage ask too.
			select {
			case <-ctx.Done():
				return
			case <-time.After(coverageAnswerWindow):
			}
			duty.RunWoken(ctx, duty.WokenLoop{MinGap: cireconcile.VerifyInterval, Pass: h.reconciler.Verify})
		})
	}
	h.marker(ctx)
	running.Wait()
}

// passes runs the gated CI reconcile pass every reconcileInterval until ctx ends, the first at
// once where reconcileAtStart says so, and in any case no sooner than coverageAnswerWindow after
// the hold began: the processor answers a coverage ask within a second of its receipt, and the
// view asks as it starts, so the first pass takes up no head of a repository the processor
// already covers.
func (h *ciLoopsHold) passes(ctx context.Context) {
	first := coverageAnswerWindow
	if !h.reconcileAtStart {
		first = max(first, h.reconcileInterval)
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(first):
	}
	ticker := time.NewTicker(h.reconcileInterval)
	defer ticker.Stop()
	for {
		h.reconciler.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// marker writes the stopped marker once this process is registered and no live process runs the
// loops, and again every markerInterval, until ctx ends.
func (h *ciLoopsHold) marker(ctx context.Context) {
	if h.writeMarker == nil {
		h.logger.Warn("dispatch: no stopped marker under DISPATCH_CI_LOOPS=intake: it needs NATS")
		<-ctx.Done()
		return
	}
	logged := ""
	for {
		replica := h.instance()
		var runners []string
		var err error
		if replica != "" {
			runners, err = processes.CILoopRunners(ctx, h.pool)
		}
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			h.logger.Warn("dispatch: the stopped marker waits: the registry could not be read", "error", err)
		case replica != "" && len(runners) == 0:
			h.rewrite(ctx, replica)
			return
		case replica != "":
			if logged != runners[0] {
				logged = runners[0]
				h.logger.Info("dispatch: the stopped marker waits for no live server process to run the CI loops", "instances", runners)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(ciLoopsRegistryCheck):
		}
	}
}

// rewrite writes the marker now and every markerInterval until ctx ends; a write that fails is
// logged and tried again at the next registry check's pace, since the processor waits on it.
func (h *ciLoopsHold) rewrite(ctx context.Context, replica string) {
	for {
		wait := h.markerInterval
		revision, err := h.writeMarker(ctx, replica, time.Now())
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			h.logger.Warn("dispatch: the stopped marker was not written", "error", err)
			wait = ciLoopsRegistryCheck
		} else {
			h.logger.Info("dispatch: wrote the stopped marker; the intake processor takes the CI loops over", "key", redeliver.StoppedKey, "revision", revision, "again_in", h.markerInterval)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

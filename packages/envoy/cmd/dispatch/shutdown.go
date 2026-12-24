package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const stopGrace = 30 * time.Second

const natsExitCloseBound = 2 * time.Second

const shutdownExitReserve = 2*natsExitCloseBound + time.Second

// gateHandBackExitWait is how long after SIGTERM a process that keeps the webhook redelivery gate
// waits before its hard exit, so that the gate can hand the earlier sweep back its lease:
// gateStatementTimeout and gateRenewEvery for a renewal in flight at SIGTERM, its fence and its
// pass, gateHandBackBound for the hand-back, and a second to free the lease. gateHandBackExitWait
// and shutdownExitReserve must fit infra/gcp's dispatchStopGraceSeconds (55 s), the time
// Kubernetes gives Dispatch from SIGTERM to SIGKILL; TestTheHandBackFitsTheStopGraceInfraGivesDispatch
// checks it.
const gateHandBackExitWait = gateStatementTimeout + gateRenewEvery + gateHandBackBound + time.Second

// exitDeadlineAt is when a process that SIGTERM reached at now exits whatever it still waits for:
// stopGrace less shutdownExitReserve, or, while the redelivery gate has not stopped (handBack is
// its stopped channel, nil for a process that keeps no gate), gateHandBackExitWait if that is
// later.
func exitDeadlineAt(now time.Time, handBack <-chan struct{}) time.Time {
	deadline := now.Add(stopGrace - shutdownExitReserve)
	if handBack == nil {
		return deadline
	}
	select {
	case <-handBack:
		return deadline
	default:
	}
	if waited := now.Add(gateHandBackExitWait); waited.After(deadline) {
		return waited
	}
	return deadline
}

func closeNATSOnExit(clk clock.Clock, client string, closeClient func()) {
	timer := clk.NewTimer(natsExitCloseBound)
	defer timer.Stop()
	closed := make(chan struct{})
	go func() {
		closeClient()
		close(closed)
	}()
	select {
	case <-closed:
	case <-timer.C():
		select {
		case <-closed:
			return
		default:
		}
		slog.Warn("dispatch: NATS close timed out at exit", "client", client, "bound", natsExitCloseBound)
	}
}

const documentShutdownTimeout = docs.ShutdownDrainBudget + documentShutdownReserve

const documentShutdownReserve = 5 * time.Second

const httpDrainBeforeDocuments = stopGrace - shutdownExitReserve - documentShutdownTimeout

const silentProbes = 3

const drainPollInterval = 250 * time.Millisecond

type silenceBounds struct {
	clock               clock.Clock
	probeTimeout, pause time.Duration
}

func shutdownProbes(probe time.Duration) silenceBounds {
	if probe <= 0 {
		return silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval}
	}
	return silenceBounds{clock: clock.Real(), probeTimeout: probe, pause: min(probe/8, drainPollInterval)}
}

var processStarted = time.Now()

func startServing(cancel context.CancelFunc, server *http.Server, listener net.Listener) <-chan error {
	serveErr := make(chan error, 1)
	go func() {
		slog.Info("dispatch: listening", "addr", listener.Addr().String(), "since_start_ms", time.Since(processStarted).Milliseconds())
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("dispatch: serve", "error", err)
			serveErr <- err
			cancel()
		}
	}()
	return serveErr
}

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, server *http.Server, serveErr <-chan error,
	documentService *docs.Service, pool *store.Pool, armExit func(time.Time), waitBackground, waitIntakes, deregister func(), lost <-chan error, outboxStopped, handBack <-chan struct{}, httpDrain time.Duration, probes silenceBounds) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := exitDeadlineAt(time.Now(), handBack)
	armExit(exitDeadline)
	pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(clock.Real(), server, documentService, pool, waitBackground, waitIntakes, deregister, outboxStopped, handBack, httpDrain, exitDeadline, probes)
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

func shutdown(c clock.Clock, server *http.Server, documentService *docs.Service, pool *store.Pool, waitBackground, waitIntakes, deregister func(), outboxStopped, handBack <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		if err := server.Shutdown(context.Background()); err != nil {
			slog.Warn("dispatch: shutdown", "error", err)
		}
	}()
	select {
	case <-drained:
	case <-c.After(httpDrain):
		slog.Warn("dispatch: settle documents with requests still in flight")
	}
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := documentService.Shutdown(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	waitBackground()
	waitIntakes()
	if !stoppedBy(c, handBack, exitDeadline) {
		slog.Warn("dispatch: exit with the webhook redelivery gate still handing the earlier sweep back its lease", "deadline", exitDeadline)
	}
	if waitUntilIdle(drained, pool, probes) {
		if !stoppedBy(c, outboxStopped, exitDeadline) {
			slog.Warn("dispatch: close the pool with the events outbox still stopping", "deadline", exitDeadline)
		}
		deregister()
		closePool(pool, probes)
	}
}

// stoppedBy waits until stopped closes or by passes, and answers whether stopped closed; a nil
// stopped, a loop the process did not start, answers true at once.
func stoppedBy(c clock.Clock, stopped <-chan struct{}, by time.Time) bool {
	if stopped == nil {
		return true
	}
	deadline, cancel := c.WithDeadline(context.Background(), by)
	defer cancel()
	select {
	case <-stopped:
		return true
	case <-deadline.Done():
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	}
}

func waitUntilIdle(drained <-chan struct{}, pool *store.Pool, bounds silenceBounds) bool {
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-drained:
			if before.InUse == 0 {
				return true
			}
		default:
		}
		if silent.probe(pool, before) {
			return false
		}
		<-bounds.clock.After(bounds.pause)
	}
}

func closePool(pool *store.Pool, bounds silenceBounds) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		pool.Close()
	}()
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-closed:
			return
		case <-bounds.clock.After(bounds.pause):
		}
		if silent.probe(pool, before) {
			return
		}
	}
}

type silence struct {
	failed int
	bounds silenceBounds
}

func (s *silence) probe(pool *store.Pool, before store.ConnectionUse) bool {
	probing, cancel := s.bounds.clock.WithTimeout(context.Background(), s.bounds.probeTimeout)
	defer cancel()
	_, err := pool.HealthyOn(probing, s.bounds.clock)
	after := pool.Use()
	if err == nil || after.Returned > before.Returned {
		s.failed = 0
		return false
	}
	if s.failed++; s.failed < silentProbes {
		return false
	}
	slog.Warn("dispatch: exit with database connections still in use once the database stopped answering",
		"in_use", after.InUse, "failed_probes", s.failed, "error", err)
	return true
}

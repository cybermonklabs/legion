package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const stopGrace = 30 * time.Second

const natsExitCloseBound = 2 * time.Second

const shutdownExitReserve = 2*natsExitCloseBound + time.Second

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
	documentService *docs.Service, pool *store.Pool, armExit func(time.Time), waitBackground, waitIntakes, closeAfterDrain func(), running func() map[string]int,
	deregister func(), lost <-chan error, outboxStopped <-chan struct{}, httpDrain time.Duration, probes silenceBounds) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	armExit(exitDeadline)
	pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(clock.Real(), server, documentService, pool, waitBackground, waitIntakes, closeAfterDrain, running, deregister, outboxStopped, httpDrain, exitDeadline, probes)
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

func shutdown(c clock.Clock, server *http.Server, documentService *docs.Service, pool *store.Pool, waitBackground, waitIntakes, closeAfterDrain func(), running func() map[string]int,
	deregister func(), outboxStopped <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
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
	joined, joins := startJoins(drained, waitBackground, waitIntakes, closeAfterDrain)
	if waitUntilIdle(joined, joins, running, pool, probes) {
		waitForOutbox(c, outboxStopped, exitDeadline)
		deregister()
		closePool(pool, probes)
	}
}

func waitForOutbox(c clock.Clock, outboxStopped <-chan struct{}, by time.Time) {
	if outboxStopped == nil {
		return
	}
	deadline, cancel := c.WithDeadline(context.Background(), by)
	defer cancel()
	select {
	case <-outboxStopped:
	case <-deadline.Done():
		select {
		case <-outboxStopped:
			return
		default:
		}
		slog.Warn("dispatch: close the pool with the events outbox still stopping", "deadline", by)
	}
}

type shutdownJoin struct {
	step     string
	returned <-chan struct{}
}

func startJoins(drained <-chan struct{}, waitBackground, waitIntakes, closeAfterDrain func()) (<-chan struct{}, []shutdownJoin) {
	background, intakes, afterDrain := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		waitBackground()
		close(background)
		waitIntakes()
		close(intakes)
		<-drained
		closeAfterDrain()
		close(afterDrain)
	}()
	return afterDrain, []shutdownJoin{{"background", background}, {"intakes", intakes}, {"http_drain", drained}, {"after_drain", afterDrain}}
}

func waitUntilIdle(joined <-chan struct{}, joins []shutdownJoin, running func() map[string]int, pool *store.Pool, bounds silenceBounds) bool {
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-joined:
			if before.InUse == 0 {
				return true
			}
		default:
		}
		if silent.probe(pool, before) {
			warnStillJoining(joins, running())
			return false
		}
		<-bounds.clock.After(bounds.pause)
	}
}

const stillJoiningWarning = "dispatch: stopped waiting for background work once the database stopped answering"

func warnStillJoining(joins []shutdownJoin, running map[string]int) {
	var waiting []string
	for _, join := range joins {
		select {
		case <-join.returned:
		default:
			waiting = append(waiting, join.step)
		}
	}
	if len(waiting) == 0 && len(running) == 0 {
		return
	}
	attrs := []any{"waiting_for", waiting}
	for _, kind := range slices.Sorted(maps.Keys(running)) {
		attrs = append(attrs, kind, running[kind])
	}
	slog.Warn(stillJoiningWarning, attrs...)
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

package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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

const (
	accessLineCap = 4096
	accessByteCap = 8 << 20
)

const accessDrainBound = 5 * time.Second

func startServing(ctx context.Context, cancel context.CancelFunc, server *http.Server, listener net.Listener) <-chan error {
	serveErr := make(chan error, 1)
	if ctx.Err() != nil {
		_ = listener.Close()
		return serveErr
	}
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

type shutdownPlan struct {
	server        *http.Server
	documents     *docs.Service
	pool          *store.Pool
	background    []shutdownStep
	intakes       *intakeJoin
	stopAdmission func()
	running       func() map[string]int
	deregister    func()
	outboxStopped <-chan struct{}
	httpDrain     time.Duration
	probes        silenceBounds
	lines         *accesslog.Lines
}

type shutdownStep struct {
	name string
	wait func()
}

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, serveErr, lost <-chan error, armExit func(time.Time), plan shutdownPlan) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	armExit(exitDeadline)
	plan.pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(clock.Real(), plan, exitDeadline)
	plan.lines.Close(max(0, min(accessDrainBound, time.Until(exitDeadline))))
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

func shutdown(c clock.Clock, plan shutdownPlan, exitDeadline time.Time) {
	steps := append(slices.Clip(plan.background), plan.intakes.handToShutdown()...)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		if err := plan.server.Shutdown(context.Background()); err != nil {
			slog.Warn("dispatch: shutdown", "error", err)
		}
	}()
	inFlight := false
	select {
	case <-drained:
	case <-c.After(plan.httpDrain):
		inFlight = true
	}
	plan.stopAdmission()
	if inFlight {
		slog.Warn("dispatch: settle documents with requests still in flight")
	}
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := plan.documents.Shutdown(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	switch waitUntilIdle(c, startJoins(drained, steps), plan, exitDeadline) {
	case poolIdle:
		waitForOutbox(c, plan.outboxStopped, exitDeadline)
		plan.deregister()
		closePool(plan.pool, plan.probes)
	case exitDeadlinePassed:
		plan.deregister()
	case databaseSilent:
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

type shutdownJoins struct {
	step    atomic.Pointer[string]
	drained <-chan struct{}
	joined  chan struct{}
}

func startJoins(drained <-chan struct{}, steps []shutdownStep) *shutdownJoins {
	joins := &shutdownJoins{drained: drained, joined: make(chan struct{})}
	go func() {
		defer close(joins.joined)
		for _, step := range steps {
			joins.run(step)
		}
	}()
	return joins
}

func (j *shutdownJoins) run(step shutdownStep) {
	j.step.Store(&step.name)
	step.wait()
	j.step.Store(nil)
}

func (j *shutdownJoins) held() []string {
	if step := j.step.Load(); step != nil {
		return []string{*step}
	}
	return nil
}

func (j *shutdownJoins) waiting() []string {
	waiting := j.held()
	if !isClosed(j.drained) {
		waiting = append(waiting, "http_drain")
	}
	return waiting
}

type joinEnd uint8

const (
	poolIdle joinEnd = iota
	databaseSilent
	exitDeadlinePassed
)

func waitUntilIdle(c clock.Clock, joins *shutdownJoins, plan shutdownPlan, exitDeadline time.Time) joinEnd {
	silent := silence{bounds: plan.probes}
	warned := false
	for {
		drained, joined := isClosed(joins.drained), isClosed(joins.joined)
		before := plan.pool.Use()
		if drained && joined && before.InUse == 0 {
			return poolIdle
		}
		if !c.Now().Before(exitDeadline) {
			held, running := joins.held(), plan.running()
			if !warned && (drained || len(held) != 0 || len(running) != 0) {
				warned = true
				slog.Warn(joinsPastDeadlineWarning, append(stillJoining(held, running), "connections_in_use", before.InUse)...)
			}
			if drained {
				if silent.failed > 0 {
					return databaseSilent
				}
				return exitDeadlinePassed
			}
		}
		if silent.probe(plan.pool, before) {
			if waiting, running := joins.waiting(), plan.running(); len(waiting) != 0 || len(running) != 0 {
				slog.Warn(stillJoiningWarning, stillJoining(waiting, running)...)
			}
			return databaseSilent
		}
		<-plan.probes.clock.After(plan.probes.pause)
	}
}

const (
	stillJoiningWarning      = "dispatch: stopped waiting for background work once the database stopped answering"
	joinsPastDeadlineWarning = "dispatch: stopped waiting for background work at the exit deadline"
)

func stillJoining(waiting []string, running map[string]int) []any {
	attrs := []any{"waiting_for", waiting}
	for _, kind := range slices.Sorted(maps.Keys(running)) {
		attrs = append(attrs, kind, running[kind])
	}
	return attrs
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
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

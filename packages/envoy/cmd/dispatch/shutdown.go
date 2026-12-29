package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync"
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

func closeNATSOnExit(clk clock.Clock, client string, closeClient func()) (closed <-chan struct{}, expired bool) {
	timer := clk.NewTimer(natsExitCloseBound)
	defer timer.Stop()
	done := make(chan struct{})
	go func() {
		closeClient()
		close(done)
	}()
	select {
	case <-done:
		return done, false
	case <-timer.C():
		select {
		case <-done:
			return done, false
		default:
		}
		slog.Warn("dispatch: NATS close timed out at exit", "client", client, "bound", natsExitCloseBound)
		return done, true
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
		close(serveErr)
		return serveErr
	}
	go func() {
		defer close(serveErr)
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
	continuation  shutdownContinuation
}

type shutdownStep struct {
	name string
	wait func()
}

type shutdownContinuation struct {
	waitServing      func() error
	normalIdle       func()
	finishBackground func()
}

func (state *startupState) normalIdleContinuation() shutdownContinuation {
	background, closeSource := state.background, state.closeAgentStream
	outboxStopped, relay, producers, bodies := state.outboxStopped, &state.relayWork, &state.publisherProducers, &state.nonGitHubBodies
	stopCIPolling, stopGitHubRate, closeReceipts := state.stopCIPolling, state.stopGitHubRate, state.closeReceipts
	publisher, announcerRequests := state.publisherExit, &state.announcerRequests
	privateProjectsStopped, privateProjectsCaptured := state.privateProjectsStopped, state.privateProjectsCaptured
	return shutdownContinuation{
		normalIdle: func() {
			if stopCIPolling != nil {
				stopCIPolling()
			}
			if outboxStopped != nil {
				<-outboxStopped
			}
			relay.Close()
			producers.Close()
			if stopGitHubRate != nil {
				stopGitHubRate()
			}
			if closeReceipts != nil {
				closeReceipts()
			}
			if privateProjectsStopped != nil {
				<-privateProjectsStopped
			}
			bodies.Close()
			var captures sync.WaitGroup
			if privateProjectsCaptured != nil {
				captures.Go(privateProjectsCaptured)
			}
			if publisher != nil {
				captures.Go(publisher.closeCaptured)
			}
			captures.Wait()
			announcerRequests.Close()
		},
		finishBackground: func() {
			if outboxStopped != nil {
				<-outboxStopped
			}
			relay.Close()
			producers.Close()
			if privateProjectsStopped != nil {
				<-privateProjectsStopped
			}
			bodies.Close()
			announcerRequests.Close()
			if background.Wait != nil {
				background.Wait()
			}
			if closeSource != nil {
				closeSource()
			}
		},
	}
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
	plan.continuation.waitServing = func() error {
		var serveFailure error
		for err := range serveErr {
			serveFailure = err
		}
		if serveFailure != nil {
			return serveFailure
		}
		return refused
	}
	err := shutdown(clock.Real(), plan, exitDeadline)
	plan.lines.Close(max(0, min(accessDrainBound, time.Until(exitDeadline))))
	return exitDeadline, err
}

func shutdown(c clock.Clock, plan shutdownPlan, exitDeadline time.Time) error {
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
	joins := startJoins(drained, steps)
	idle := waitUntilIdle(joins, plan.running, plan.pool, plan.probes)
	if idle {
		waitForOutbox(c, plan.outboxStopped, exitDeadline)
	}
	var err error
	if plan.continuation.waitServing != nil {
		err = plan.continuation.waitServing()
	}
	if !idle {
		return err
	}
	if err == nil && plan.continuation.normalIdle != nil {
		plan.continuation.normalIdle()
	}
	if plan.continuation.finishBackground != nil {
		plan.continuation.finishBackground()
	}
	plan.deregister()
	closePool(plan.pool, plan.probes)
	return err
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
		<-drained
	}()
	return joins
}

func (j *shutdownJoins) run(step shutdownStep) {
	j.step.Store(&step.name)
	step.wait()
	j.step.Store(nil)
}

func (j *shutdownJoins) waiting() []string {
	var waiting []string
	if step := j.step.Load(); step != nil {
		waiting = append(waiting, *step)
	}
	if !isClosed(j.drained) {
		waiting = append(waiting, "http_drain")
	}
	return waiting
}

func waitUntilIdle(joins *shutdownJoins, running func() map[string]int, pool *store.Pool, bounds silenceBounds) bool {
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-joins.joined:
			if before.InUse == 0 {
				return true
			}
		default:
		}
		if silent.probe(pool, before) {
			warnStillJoining(joins.waiting(), running())
			return false
		}
		<-bounds.clock.After(bounds.pause)
	}
}

const stillJoiningWarning = "dispatch: stopped waiting for background work once the database stopped answering"

func warnStillJoining(waiting []string, running map[string]int) {
	if len(waiting) == 0 && len(running) == 0 {
		return
	}
	attrs := []any{"waiting_for", waiting}
	for _, kind := range slices.Sorted(maps.Keys(running)) {
		attrs = append(attrs, kind, running[kind])
	}
	slog.Warn(stillJoiningWarning, attrs...)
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

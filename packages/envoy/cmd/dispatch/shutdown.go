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
	"time"

	"github.com/sjawhar/envoy/clock"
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

func startServing(cancel context.CancelFunc, server *http.Server, listener net.Listener) <-chan error {
	serveErr := make(chan error, 1)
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
	server          *http.Server
	documents       *docs.Service
	pool            *store.Pool
	armExit         func(time.Time)
	lost            <-chan error
	background      []shutdownStep
	intakes         *intakeJoin
	closeAfterDrain func()
	running         func() map[string]int
	deregister      func()
	outboxStopped   <-chan struct{}
	httpDrain       time.Duration
	probes          silenceBounds
	continuation    shutdownContinuation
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
			if background.Wait != nil {
				background.Wait()
			}
			if closeSource != nil {
				closeSource()
			}
		},
	}
}

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, serveErr <-chan error, plan shutdownPlan) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-plan.lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	plan.armExit(exitDeadline)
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
	return exitDeadline, shutdown(clock.Real(), plan, exitDeadline)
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
	select {
	case <-drained:
	case <-c.After(plan.httpDrain):
		slog.Warn("dispatch: settle documents with requests still in flight")
	}
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := plan.documents.Shutdown(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	joined, joins := startJoins(drained, steps, plan.closeAfterDrain)
	idle := waitUntilIdle(joined, joins, plan.running, plan.pool, plan.probes)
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

type shutdownJoin struct {
	step              string
	started, returned <-chan struct{}
}

func joinStep(name string, wait func()) (shutdownJoin, func()) {
	started, returned := make(chan struct{}), make(chan struct{})
	return shutdownJoin{name, started, returned}, func() {
		close(started)
		wait()
		close(returned)
	}
}

func startJoins(drained <-chan struct{}, steps []shutdownStep, closeAfterDrain func()) (<-chan struct{}, []shutdownJoin) {
	joins := make([]shutdownJoin, 0, len(steps)+2)
	runs := make([]func(), 0, len(steps))
	for _, step := range steps {
		join, run := joinStep(step.name, step.wait)
		joins, runs = append(joins, join), append(runs, run)
	}
	draining := make(chan struct{})
	close(draining)
	afterDrain, runAfterDrain := joinStep("after_drain", closeAfterDrain)
	joins = append(joins, shutdownJoin{"http_drain", draining, drained}, afterDrain)
	go func() {
		for _, run := range runs {
			run()
		}
		<-drained
		runAfterDrain()
	}()
	return afterDrain.returned, joins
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
		if isClosed(join.started) && !isClosed(join.returned) {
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

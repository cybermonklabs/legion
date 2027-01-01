package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
)

const stopGrace = 30 * time.Second

const natsExitCloseBound = 2 * time.Second

const shutdownExitReserve = 2*natsExitCloseBound + time.Second

type natsExitClient struct {
	name  string
	close func()
}

func closeNATSOnExit(clk clock.Clock, clients ...natsExitClient) (late []<-chan struct{}) {
	bound, cancel := clk.WithTimeout(context.Background(), natsExitCloseBound)
	defer cancel()
	closed := make([]chan struct{}, len(clients))
	for i, client := range clients {
		closed[i] = make(chan struct{})
		go func() {
			client.close()
			close(closed[i])
		}()
	}
	for i, client := range clients {
		select {
		case <-closed[i]:
		case <-bound.Done():
			select {
			case <-closed[i]:
			default:
				slog.Warn("dispatch: NATS close timed out at exit", "client", client.name, "bound", natsExitCloseBound)
				late = append(late, closed[i])
			}
		}
	}
	return late
}

const documentShutdownTimeout = docs.ShutdownDrainBudget + documentShutdownReserve

const documentShutdownReserve = 5 * time.Second

const shutdownAfterDrain = documentShutdownTimeout + shutdownExitReserve

const httpDrainBeforeDocuments = stopGrace - shutdownAfterDrain

func shutdownGrace(configured time.Duration) time.Duration {
	return cmp.Or(configured, stopGrace)
}

func httpDrainWithin(grace time.Duration) time.Duration {
	return grace - shutdownAfterDrain
}

const silentProbes = 3

const drainPollInterval = 250 * time.Millisecond

type silenceBounds struct {
	clock               clock.Clock
	probeTimeout, pause time.Duration
}

func shutdownProbes(probe time.Duration) silenceBounds {
	probe = cmp.Or(probe, store.HealthProbeTimeout)
	return silenceBounds{clock: clock.Real(), probeTimeout: probe, pause: min(probe/8, drainPollInterval)}
}

var processStarted = time.Now()

const (
	queuedWriteCap = 4096
	queuedByteCap  = 8 << 20
)

const accessDrainBound = 5 * time.Second

const logExitMargin = 500 * time.Millisecond

const diagnosticLinesMetric = "envoy_dispatch_diagnostic_lines_total"

const diagnosticLinesHelp = "Writes to the diagnostic queue and the stop-report queue, each of one or more log lines (the event log goes through neither),"

type switchedLines struct {
	direct io.Writer
	queue  atomic.Pointer[accesslog.Lines]
}

func (s *switchedLines) Write(lines []byte) (int, error) {
	if queue := s.queue.Load(); queue != nil {
		return queue.Write(lines)
	}
	return s.direct.Write(lines)
}

func (state *startupState) startLogLines() func() {
	outcomes := accesslog.NewLineCounter(state.met, diagnosticLinesMetric, diagnosticLinesHelp)
	queueNamed := func(name string) *accesslog.Lines {
		warn := logging.NewCloudHandler(os.Stderr).WithAttrs([]slog.Attr{slog.String("queue", name)})
		return accesslog.NewLines(os.Stderr, warn, outcomes, queuedWriteCap, queuedByteCap)
	}
	state.diagnostics, state.stopReport = queueNamed("diagnostic"), queueNamed("stop-report")
	state.log.queue.Store(state.diagnostics)
	if state.signals.Err() != nil {
		state.stopWork()
	} else {
		context.AfterFunc(state.signals, state.stopWork)
	}
	return state.closeLogLines
}

func (state *startupState) stopWork() {
	state.log.queue.Store(state.stopReport)
	state.cancelWork(context.Cause(state.signals))
}

func (state *startupState) closeLogLines() {
	by := time.Now().Add(accessDrainBound)
	if exit := state.exitDeadline.Add(shutdownExitReserve - logExitMargin); !state.exitDeadline.IsZero() && exit.Before(by) {
		by = exit
	}
	state.log.queue.Store(state.stopReport)
	state.diagnostics.Close(max(0, time.Until(by)))
	state.stopReport.Close(max(0, time.Until(by)))
}

func (state *startupState) beginStop(exitDeadline time.Time) {
	state.exitDeadline = exitDeadline
	if err := serveMetricsUntilExit(state.listener, state.met.Handler()); err != nil {
		slog.Warn("dispatch: /metrics ends with the server's listener", "error", err)
	}
	state.background.ArmExit(exitDeadline)
	if state.armAgentStream != nil {
		state.armAgentStream(exitDeadline.Add(-natsExitCloseBound))
	}
}

func serveMetricsUntilExit(listener net.Listener, metrics http.Handler) error {
	tcp, ok := listener.(*net.TCPListener)
	if !ok {
		return fmt.Errorf("a %T has no TCP socket to duplicate", listener)
	}
	socket, err := duplicateListenerSocket(tcp)
	if err != nil {
		return err
	}
	defer socket.Close()
	kept, err := net.FileListener(socket)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	metricsPath.Handle(mux, metrics)
	mux.HandleFunc("/", routes.RefuseWhileStarting)
	server := newHTTPServer(refuseContentSniffing(mux), nil, httpanswer.Options{})
	server.SetKeepAlivesEnabled(false)
	go func() { _ = server.Serve(kept) }()
	return nil
}

func duplicateListenerSocket(tcp *net.TCPListener) (*os.File, error) {
	raw, err := tcp.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd int
	var duplicateErr error
	if err := raw.Control(func(original uintptr) {
		fd, duplicateErr = unix.FcntlInt(original, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return nil, err
	}
	if duplicateErr != nil {
		return nil, duplicateErr
	}
	return os.NewFile(uintptr(fd), "dispatch-metrics"), nil
}

func closeAccessLines(lines *accesslog.Lines, bound time.Duration) {
	if abandoned := lines.Close(bound); abandoned > 0 {
		slog.Warn("dispatch: access lines abandoned at shutdown", "lines", abandoned, "bound", bound.String())
	}
}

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
	progress      *stopProgress
	server        *http.Server
	documents     *docs.Service
	pool          *store.Pool
	background    []stopStep
	intakes       *intakeJoin
	stopAdmission func()
	running       func() map[string]int
	deregister    func()
	outboxStopped <-chan struct{}
	stopCount     func()
	grace         time.Duration
	httpDrain     time.Duration
	probes        silenceBounds
	lines         *accesslog.Lines
	continuation  shutdownContinuation
}

type shutdownContinuation struct {
	steps            *heldSteps
	waitServing      func() error
	normalIdle       func()
	finishBackground func()
}

func (state *startupState) normalIdleContinuation() shutdownContinuation {
	background, closeSource := state.background, state.closeAgentStream
	outboxStopped, relay, producers, bodies := state.outboxStopped, &state.relayWork, &state.publisherProducers, &state.nonGitHubBodies
	stopCIPolling, stopGitHubRate, closeReceipts := state.stopCIPolling, state.stopGitHubRate, state.closeReceipts
	publisher, outbox, roleService, announcerRequests := state.publisherExit, state.outboxExit, state.roleServiceExit, &state.announcerRequests
	privateProjectsStopped, privateProjectsCaptured := state.privateProjectsStopped, state.privateProjectsCaptured
	steps := &heldSteps{}
	return shutdownContinuation{
		steps: steps,
		normalIdle: func() {
			steps.end("CI polling", stopCIPolling)
			steps.await("events outbox", outboxStopped)
			steps.end("relays of the events outbox", relay.Close)
			steps.end("producers of the NATS publisher", producers.Close)
			steps.end("GitHub rate publisher", stopGitHubRate)
			steps.end("receipts of the GitHub calls", closeReceipts)
			steps.await("private-projects writer", privateProjectsStopped)
			steps.end("background loops", bodies.Close)
			var captures []func()
			capture := func(client string, end func()) {
				captures = append(captures, func() { steps.end("NATS connection of "+client, end) })
			}
			capture("rooms", state.closeRooms)
			capture("private-projects", privateProjectsCaptured)
			if publisher != nil {
				capture("publisher", publisher.closeCaptured)
			}
			if outbox != nil {
				capture("outbox", outbox.closeCaptured)
			}
			if roleService != nil {
				capture("role-service", roleService.closeCaptured)
			}
			closeTogether(captures...)
			steps.end("requests of the startup announcer", announcerRequests.Close)
		},
		finishBackground: func() {
			steps.await("events outbox", outboxStopped)
			steps.end("relays of the events outbox", relay.Close)
			steps.end("producers of the NATS publisher", producers.Close)
			steps.await("private-projects writer", privateProjectsStopped)
			steps.end("background loops", bodies.Close)
			steps.end("requests of the startup announcer", announcerRequests.Close)
			steps.end("work and queued publishes of the API", background.Wait)
			steps.end("NATS connection of agent-stream", closeSource)
		},
	}
}

func (plan shutdownPlan) withTimingDefaults() shutdownPlan {
	plan.grace = shutdownGrace(plan.grace)
	plan.httpDrain = cmp.Or(plan.httpDrain, httpDrainWithin(plan.grace))
	return plan
}

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, serveErr, lost <-chan error, beginStop func(exitDeadline time.Time), plan shutdownPlan) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	plan = plan.withTimingDefaults()
	exitDeadline := plan.progress.clock.Now().Add(plan.grace - shutdownExitReserve)
	beginStop(exitDeadline)
	plan.pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	var ended error
	plan.continuation.waitServing = func() error {
		for err := range serveErr {
			ended = err
		}
		if ended == nil {
			ended = refused
		}
		return ended
	}
	shutdown(plan, exitDeadline)
	closeAccessLines(plan.lines, max(0, min(accessDrainBound, exitDeadline.Sub(plan.progress.clock.Now()))))
	return exitDeadline, ended
}

func shutdown(plan shutdownPlan, exitDeadline time.Time) {
	progress, c := plan.progress, plan.progress.clock
	progress.begin(requestsInFlight)
	progress.reportPast(exitDeadline, plan.pool)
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
	progress.begin("document service")
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := plan.documents.Shutdown(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	joins := startJoins(c, drained, steps)
	progress.follow(func() (string, time.Time) { return joins.waitsFor(plan.pool) })
	end := waitUntilIdle(c, joins, plan, exitDeadline.Add(drainPollInterval))
	outboxDone := false
	if end == poolIdle {
		progress.begin("events outbox")
		outboxDone = waitForOutbox(c, plan.outboxStopped, exitDeadline)
	}
	served := true
	if plan.continuation.waitServing != nil {
		progress.begin("HTTP server")
		served = plan.continuation.waitServing() == nil
	}
	if end == databaseSilent {
		return
	}
	if outboxDone {
		began := c.Now()
		progress.follow(func() (string, time.Time) {
			return strings.Join(plan.continuation.waitingFor(), ", "), began
		})
		if !plan.continuation.finishBy(c, served, exitDeadline.Add(2*natsExitCloseBound)) {
			slog.Warn(exitUnfinishedWarning, stillJoining(plan.continuation.waitingFor(), plan.running())...)
			end = exitDeadlinePassed
		}
	}
	progress.wait("registry entry", plan.deregister)
	if end == poolIdle {
		if plan.stopCount != nil {
			progress.wait("count of committed events", plan.stopCount)
		}
		progress.begin("close of the connection pools")
		closePool(plan.pool, plan.probes)
	}
}

type stopStep struct {
	name string
	wait func()
}

func waitAll(steps []stopStep) {
	for _, step := range steps {
		step.wait()
	}
}

const (
	natsExit              = "NATS connections and their work"
	exitUnfinishedWarning = "dispatch: stopped waiting for the NATS connections' work after the exit deadline"
)

func (p shutdownContinuation) waitingFor() []string {
	if p.steps == nil {
		return []string{natsExit}
	}
	return p.steps.waiting()
}

func (p shutdownContinuation) finishBy(c clock.Clock, served bool, by time.Time) bool {
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if served && p.normalIdle != nil {
			p.normalIdle()
		}
		if p.finishBackground != nil {
			p.finishBackground()
		}
	}()
	return closedBy(c, finished, by)
}

func closedBy(c clock.Clock, done <-chan struct{}, by time.Time) bool {
	deadline, cancel := c.WithDeadline(context.Background(), by)
	defer cancel()
	select {
	case <-done:
		return true
	case <-deadline.Done():
		return isClosed(done)
	}
}

func waitForOutbox(c clock.Clock, outboxStopped <-chan struct{}, by time.Time) bool {
	if outboxStopped == nil || closedBy(c, outboxStopped, by) {
		return true
	}
	slog.Warn("dispatch: close the pool with the events outbox still stopping", "deadline", by)
	return false
}

type shutdownJoins struct {
	clock   clock.Clock
	began   time.Time
	step    atomic.Pointer[heldStep]
	passed  atomic.Bool
	drained <-chan struct{}
	joined  chan struct{}
}

type heldStep struct {
	name  string
	began time.Time
}

func startJoins(c clock.Clock, drained <-chan struct{}, steps []stopStep) *shutdownJoins {
	joins := &shutdownJoins{clock: c, began: c.Now(), drained: drained, joined: make(chan struct{})}
	go func() {
		defer close(joins.joined)
		for _, step := range steps {
			joins.run(step)
		}
	}()
	return joins
}

func (j *shutdownJoins) run(step stopStep) {
	j.step.Store(&heldStep{step.name, j.clock.Now()})
	step.wait()
	j.step.Store(nil)
}

func (j *shutdownJoins) held() []string {
	if step := j.step.Load(); step != nil {
		return []string{step.name}
	}
	return nil
}

func (j *shutdownJoins) waiting() []string {
	waiting := j.held()
	if !isClosed(j.drained) {
		waiting = append(waiting, requestsInFlight)
	}
	return waiting
}

type joinEnd uint8

const (
	poolIdle joinEnd = iota
	databaseSilent
	exitDeadlinePassed
)

func waitUntilIdle(c clock.Clock, joins *shutdownJoins, plan shutdownPlan, passAt time.Time) joinEnd {
	idle := func() bool {
		return isClosed(joins.drained) && isClosed(joins.joined) && plan.pool.Use().InUse == 0
	}
	silent := silence{bounds: plan.probes}
	for {
		drained := isClosed(joins.drained)
		before := plan.pool.Use()
		if idle() {
			return poolIdle
		}
		if !c.Now().Before(passAt) {
			held, running := joins.held(), plan.running()
			if !joins.passed.Load() && (drained || len(held) != 0 || len(running) != 0) {
				joins.passed.Store(true)
				slog.Warn(joinsPastDeadlineWarning, append(stillJoining(held, running), "connections_in_use", before.InUse)...)
			}
			if drained {
				if silent.failed > 0 {
					return databaseSilent
				}
				return exitDeadlinePassed
			}
		}
		if silent.probe(plan.pool, before, idle) {
			if waiting, running := joins.waiting(), plan.running(); len(waiting) != 0 || len(running) != 0 {
				slog.Warn(stillJoiningWarning, stillJoining(waiting, running)...)
			}
			return databaseSilent
		}
		if !idle() {
			<-plan.probes.clock.After(plan.probes.pause)
		}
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
	allButHealth := func() bool { return closedButHealth(pool) }
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-closed:
			return
		case <-bounds.clock.After(bounds.pause):
		}
		if silent.probe(pool, before, allButHealth) || allButHealth() {
			return
		}
	}
}

func closedButHealth(pool *store.Pool) bool {
	ended, end := context.WithCancel(context.Background())
	end()
	_, err := pool.HealthyOn(ended, nil)
	return errors.Is(err, store.ErrPoolClosed)
}

type silence struct {
	failed int
	bounds silenceBounds
}

func (s *silence) probe(pool *store.Pool, before store.ConnectionUse, done func() bool) bool {
	began := s.bounds.clock.Now()
	probing, end := s.bounds.clock.WithTimeout(context.Background(), s.bounds.probeTimeout)
	ended := make(chan bool, 1)
	go func() { ended <- s.bounds.endOnce(probing, end, began, done) }()
	_, err := pool.HealthyOn(probing, s.bounds.clock)
	end()
	over := <-ended || done()
	after := pool.Use()
	if err == nil || over || after.Returned > before.Returned {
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

func (b silenceBounds) endOnce(probing context.Context, end context.CancelFunc, began time.Time, done func() bool) bool {
	for at := began.Add(b.pause); !done(); at = at.Add(b.pause) {
		if !at.Before(began.Add(b.probeTimeout)) {
			return false
		}
		next := b.clock.NewTimerAt(at)
		select {
		case <-probing.Done():
			next.Stop()
			return false
		case <-next.C():
		}
	}
	end()
	return true
}

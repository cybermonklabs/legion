package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const stopGrace = 30 * time.Second

const natsExitCloseBound = 2 * time.Second

const shutdownExitReserve = 2*natsExitCloseBound + time.Second

const gateHandBackExitWait = gateStatementTimeout + gateRenewEvery + gateHandBackBound + time.Second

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
	state.diagnostics = accesslog.NewLines(os.Stderr, outcomes, queuedWriteCap, queuedByteCap)
	state.stopReport = accesslog.NewLines(os.Stderr, outcomes, queuedWriteCap, queuedByteCap)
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
	if err := serveMetricsUntilExit(state.listener, state.met.Handler()); err != nil {
		slog.Warn("dispatch: /metrics ends with the server's listener", "error", err)
	}
	state.background.ArmExit(exitDeadline)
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
	server := newHTTPServer(refuseContentSniffing(mux), time.Now, nil)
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

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, progress *stopProgress, server *http.Server, serveErr <-chan error,
	documentService *docs.Service, pool *store.Pool, beginStop func(exitDeadline time.Time), waits []stopStep, deregister func(), lost <-chan error, outboxStopped, handBack <-chan struct{}, httpDrain time.Duration, probes silenceBounds,
	lines *accesslog.Lines) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := exitDeadlineAt(time.Now(), handBack)
	beginStop(exitDeadline)
	pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(progress, server, documentService, pool, waits, deregister, outboxStopped, handBack, httpDrain, exitDeadline, probes)
	closeAccessLines(lines, max(0, min(accessDrainBound, time.Until(exitDeadline))))
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

func shutdown(progress *stopProgress, server *http.Server, documentService *docs.Service, pool *store.Pool, waits []stopStep, deregister func(), outboxStopped, handBack <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
	c := progress.clock
	progress.begin("requests in flight")
	progress.reportPast(exitDeadline, pool)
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
	progress.begin("document service")
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := documentService.Shutdown(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	for _, step := range waits {
		progress.wait(step.name, step.wait)
	}
	if handBack != nil {
		progress.begin("webhook redelivery gate's hand-back")
		if !stoppedBy(c, handBack, exitDeadline) {
			slog.Warn("dispatch: exit with the webhook redelivery gate still handing the earlier sweep back its lease", "deadline", exitDeadline)
		}
	}
	progress.beginNamed(func() string { return stillOpen(drained, pool) })
	if waitUntilIdle(drained, pool, probes) {
		progress.begin("events outbox")
		waitForOutbox(c, outboxStopped, exitDeadline)
		progress.wait("registry entry", deregister)
		progress.begin("close of the connection pools")
		closePool(pool, probes)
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

func waitForOutbox(c clock.Clock, outboxStopped <-chan struct{}, by time.Time) {
	if !stoppedBy(c, outboxStopped, by) {
		slog.Warn("dispatch: close the pool with the events outbox still stopping", "deadline", by)
	}
}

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
	idle := func() bool {
		select {
		case <-drained:
			return pool.Use().InUse == 0
		default:
			return false
		}
	}
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		if idle() {
			return true
		}
		if silent.probe(pool, before, idle) {
			return false
		}
		if !idle() {
			<-bounds.clock.After(bounds.pause)
		}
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

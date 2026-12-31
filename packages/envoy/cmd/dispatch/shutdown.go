package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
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
	queuedWriteCap = 4096
	queuedByteCap  = 8 << 20
)

const accessDrainBound = 5 * time.Second

const logExitMargin = 500 * time.Millisecond

const diagnosticLinesMetric = "envoy_dispatch_diagnostic_lines_total"

const diagnosticLinesHelp = "Writes to the diagnostic queue and the stop-report queue, each of one or more log lines (the GitHub rate reading and the event log go through neither),"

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
	documentService *docs.Service, pool *store.Pool, beginStop func(exitDeadline time.Time), waits []stopStep, deregister func(), lost <-chan error, outboxStopped <-chan struct{}, httpDrain time.Duration, probes silenceBounds,
	lines *accesslog.Lines) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	beginStop(exitDeadline)
	pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(progress, server, documentService, pool, waits, deregister, outboxStopped, httpDrain, exitDeadline, probes)
	closeAccessLines(lines, max(0, min(accessDrainBound, time.Until(exitDeadline))))
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

func shutdown(progress *stopProgress, server *http.Server, documentService *docs.Service, pool *store.Pool, waits []stopStep, deregister func(), outboxStopped <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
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
	progress.beginNamed(func() string { return stillOpen(drained, pool) })
	if waitUntilIdle(drained, pool, probes) {
		progress.begin("events outbox")
		waitForOutbox(c, outboxStopped, exitDeadline)
		progress.wait("registry entry", deregister)
		progress.begin("close of the connection pools")
		closePool(pool, probes)
	}
}

const stopReportAfter = time.Second

type stopStep struct {
	name string
	wait func()
}

func waitAll(steps []stopStep) {
	for _, step := range steps {
		step.wait()
	}
}

type stopProgress struct {
	clock        clock.Clock
	registration *processes.Registration

	mu    sync.Mutex
	name  func() string
	began time.Time
	late  clock.Timer
}

func (p *stopProgress) begin(name string) { p.beginNamed(func() string { return name }) }

func (p *stopProgress) beginNamed(name func() string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.name, p.began = name, p.clock.Now()
}

func (p *stopProgress) wait(name string, wait func()) {
	p.begin(name)
	wait()
}

func (p *stopProgress) reportPast(exitDeadline time.Time, pool *store.Pool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.late = p.clock.AfterFunc(exitDeadline.Add(stopReportAfter).Sub(p.clock.Now()), func() { p.report(exitDeadline, pool) })
}

func (p *stopProgress) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.late != nil {
		p.late.Stop()
	}
}

func (p *stopProgress) report(exitDeadline time.Time, pool *store.Pool) {
	p.mu.Lock()
	name, began := p.name, p.began
	p.mu.Unlock()
	var inUse []string
	for _, stats := range collectPoolStats(pool, p.registration) {
		if n := stats.Stat.AcquiredConns(); n > 0 && stats.Name != store.HealthPoolName {
			inUse = append(inUse, fmt.Sprintf("%s=%d", stats.Name, n))
		}
	}
	slog.Warn("dispatch: the stop still waits after its exit deadline", "waits_for", name(), "waited", p.clock.Now().Sub(began).String(),
		"connections_in_use", strings.Join(inUse, " "), "deadline", exitDeadline)
}

func stillOpen(drained <-chan struct{}, pool *store.Pool) string {
	var open []string
	select {
	case <-drained:
	default:
		open = append(open, "requests in flight")
	}
	if pool.Use().InUse > 0 {
		open = append(open, "connections in use")
	}
	if len(open) == 0 {
		return "the next look at requests and connections"
	}
	return strings.Join(open, ", ")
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

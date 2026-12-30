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

// shutdownGrace is the stop grace a process's shutdown fits in: a deployment's stopGrace, or the
// shorter DISPATCH_TEST_STOP_GRACE of a test process.
func shutdownGrace(boot bootConfig) time.Duration {
	return cmp.Or(boot.StopGrace, stopGrace)
}

// httpDrainWithin is what grace leaves the HTTP drain after the document service's budget and the
// exit reserve; httpDrainBeforeDocuments is a deployment's.
func httpDrainWithin(grace time.Duration) time.Duration {
	return grace - shutdownExitReserve - documentShutdownTimeout
}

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

// serveWithin is serveUntilStopped within boot's stop grace (shutdownGrace): it begins the stop
// with the exit deadline at that grace less shutdownExitReserve, and drains HTTP for what the grace
// leaves (httpDrainWithin) unless DISPATCH_TEST_HTTP_DRAIN sets the drain.
func serveWithin(ctx context.Context, cancel context.CancelFunc, boot bootConfig, server *http.Server, serveErr <-chan error,
	documentService *docs.Service, pool *store.Pool, beginStop func(exitDeadline time.Time), waitBackground, waitIntakes, deregister func(), lost <-chan error, outboxStopped <-chan struct{},
	lines *accesslog.Lines) (time.Time, error) {
	grace := shutdownGrace(boot)
	return serveUntilStopped(ctx, cancel, server, serveErr, documentService, pool, beginStop, waitBackground, waitIntakes, deregister, lost, outboxStopped,
		cmp.Or(boot.HTTPDrain, httpDrainWithin(grace)), grace, shutdownProbes(boot.ShutdownProbe), lines)
}

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, server *http.Server, serveErr <-chan error,
	documentService *docs.Service, pool *store.Pool, beginStop func(exitDeadline time.Time), waitBackground, waitIntakes, deregister func(), lost <-chan error, outboxStopped <-chan struct{}, httpDrain, grace time.Duration, probes silenceBounds,
	lines *accesslog.Lines) (time.Time, error) {
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := time.Now().Add(grace - shutdownExitReserve)
	beginStop(exitDeadline)
	pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(clock.Real(), server, documentService, pool, waitBackground, waitIntakes, deregister, outboxStopped, httpDrain, exitDeadline, probes)
	closeAccessLines(lines, max(0, min(accessDrainBound, time.Until(exitDeadline))))
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

func shutdown(c clock.Clock, server *http.Server, documentService *docs.Service, pool *store.Pool, waitBackground, waitIntakes, deregister func(), outboxStopped <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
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
	if waitUntilIdle(drained, pool, probes) {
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

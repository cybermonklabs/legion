package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type gatedWriter struct {
	gate   chan struct{}
	opened sync.Once
	log    *logtest.Buffer
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	<-w.gate
	return w.log.Write(p)
}

func (w *gatedWriter) open() { w.opened.Do(func() { close(w.gate) }) }

// The stop's last step closes the access writer and waits for the lines queued when it began, so a
// stop writes every one of them. Stderr here takes nothing until the access writer has been closed
// (a probe line offered to it is dropped once it is), so the lines are all still queued when the
// last step begins; a stop that did not wait for the writer would return before the test opens
// stderr, and one that abandoned the queued lines would lose them.
func TestTheShutdownWritesEveryQueuedAccessLine(t *testing.T) {
	t.Parallel()
	const queued = 20
	database := storetest.Open(t)
	registry := metrics.New()
	log := &logtest.Buffer{}
	stderr := &gatedWriter{gate: make(chan struct{}), log: log}
	outcomes := accesslog.NewLineCounter(registry, accesslog.LinesMetric, "Access lines")
	lines := accesslog.NewLines(stderr, logging.NewCloudHandler(stderr), outcomes, queuedWriteCap, queuedByteCap)
	t.Cleanup(func() {
		stderr.open()
		lines.Close(accessDrainBound)
	})
	for n := range queued {
		_, _ = fmt.Fprintf(lines, "{\"time\":\"2026-12-04T09:00:00Z\",\"severity\":\"INFO\",\"message\":%q,\"n\":%d}\n", accesslog.Message, n)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	served := make(chan error, 1)
	go func() {
		server := &http.Server{Handler: http.NotFoundHandler()}
		_, err := serveUntilStopped(ctx, cancel, startServing(t.Context(), cancel, server, listener), nil, func(time.Time) {}, shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server, documents: documentService, pool: database.Pool, stopAdmission: func() {},
			running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0), lines: lines,
		})
		served <- err
	}()
	cancel()
	dropped := accesslog.LinesMetric + `{outcome="` + accesslog.LineDropped + `"}`
	abandoned := accesslog.LinesMetric + `{outcome="` + accesslog.LineAbandoned + `"}`
	testwait.Until(t, "the stop's last step to close the access writer", func() (string, bool) {
		if len(served) > 0 {
			t.Fatalf("serveUntilStopped returned before it closed the access writer, with the queued lines unwritten")
		}
		_, _ = lines.Write([]byte("{\"message\":\"probe\"}\n"))
		text := string(registry.Text(accesslog.LinesMetric))
		return text, metricSample(t, text, dropped) > 0
	})
	stderr.open()
	if err := testwait.Receive(t, "the stop", served); err != nil {
		t.Fatalf("serveUntilStopped: %v", err)
	}

	var accessLines []float64
	for _, line := range logtest.JSONLines(t, log.String()) {
		if line["message"] == accesslog.Message {
			n, _ := line["n"].(float64)
			accessLines = append(accessLines, n)
		}
	}
	if len(accessLines) != queued {
		t.Fatalf("%d access lines were written, want the %d queued when the stop began; the log:\n%s", len(accessLines), queued, log)
	}
	for want, got := range accessLines {
		if float64(want) != got {
			t.Fatalf("the access lines were written in the order %v, want 0 to %d", accessLines, queued-1)
		}
	}
	if text := string(registry.Text(accesslog.LinesMetric)); metricSample(t, text, abandoned) != 0 {
		t.Fatalf("the stop abandoned access lines that stderr took:\n%s", text)
	}
}

func TestMetricsListenerDuplicateKeepsAcceptNonblocking(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	socket, err := duplicateListenerSocket(listener)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	fd := socket.Fd()
	flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.O_NONBLOCK == 0 {
		t.Fatal("duplicating the metrics listener made its shared socket blocking")
	}
	if err := listener.SetDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	if conn, err := listener.Accept(); err == nil {
		conn.Close()
		t.Fatal("the empty listener accepted a connection")
	} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatalf("accept on the empty listener returned %v, want its deadline", err)
	}
	kept, err := net.FileListener(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", kept.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	accepted, err := kept.Accept()
	if err != nil {
		t.Fatalf("the duplicate stopped accepting when the original closed: %v", err)
	}
	accepted.Close()
	if _, err := duplicateListenerSocket(listener); err == nil {
		t.Fatal("duplicating the closed listener succeeded")
	}
}

func TestAFullLogPipeHoldsNoRequestAndHidesNoAbandonedAccessLine(t *testing.T) {
	t.Parallel()
	pipe := newFillablePipe(t)
	database := storetest.Open(t)
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		Env: githubAppEnv(t, github.URL), SettleDelay: stagedPastTheRun, Stderr: pipe.write,
	})
	pipe.follow(p)
	p.waitHealthy(t)
	server := &rulesServer{process: p, database: database}
	server.project(t, "FLP", "acme/widgets")
	issue := server.issue(t, "FLP", "A log pipe that takes nothing", "", rulesCheckBlock("c-pipe", "", "The server builds at the head."))
	_, artifactID := p.createIssue(t)
	p.editOwingSettlement(t, database, artifactID)
	cursor, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the document cursor's holder: %v", err)
	}
	t.Cleanup(func() { _ = cursor.Rollback(context.Background()) })
	if _, err := cursor.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("hold the document cursor: %v", err)
	}

	pipe.block(t)
	if err := pipe.closeFiller(); err != nil {
		t.Fatalf("close Dispatch's standard-error filler: %v", err)
	}
	result := encodedBody(t, map[string]string{"check": "c-pipe", "verdict": "fail", "commit": strings.Repeat("c", 40)})
	answered, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	dryRuns := func(phase string) {
		t.Helper()
		t.Logf("dry-run round: %s", phase)
		var round sync.WaitGroup
		for range 8 {
			round.Go(func() {
				answer, err := p.trySendWithin(answered, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", result, asUser(dispatchTestLogin))
				if err != nil || answer.status != http.StatusOK {
					t.Errorf("a result's dry run %s answered %d (%v), want 200: %s", phase, answer.status, err, answer.body)
				}
			})
		}
		round.Wait()
		if t.Failed() {
			t.FailNow()
		}
	}
	dryRuns("with the pipe full, before any notification")
	for batch := 1; metricSample(t, scrapeMetrics(t, p), droppedDiagnosticLines) == 0; batch++ {
		if _, err := database.Pool.Exec(answered, sendNotificationsDispatchLogs); err != nil {
			t.Fatalf("send Dispatch notifications it logs: %v", err)
		}
		dryRuns(fmt.Sprintf("after notification batch %d", batch))
	}
	dryRuns("after diagnostic drops")

	p.Terminate(t)
	abandoned := accesslog.LinesMetric + `{outcome="` + accesslog.LineAbandoned + `"}`
	counted := testwait.Until(t, "/metrics to count the access lines the stop abandoned", func() (float64, bool) {
		answer, err := p.trySendWithin(testwait.Context(t), http.MethodGet, "/metrics", "", nil)
		if errors.Is(err, io.EOF) || errors.Is(err, unix.ECONNRESET) {
			return 0, false
		}
		if err != nil || answer.status != http.StatusOK {
			t.Fatalf("read /metrics while Dispatch stops: status %d (%v), want 200: %s", answer.status, err, answer.body)
		}
		count := metricSample(t, string(answer.body), abandoned)
		return count, count > 0
	})
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.url("/api/v1/issues/"+issue), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = asUser(dispatchTestLogin)
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("read the shutdown refusal: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read the shutdown refusal body: %v", err)
	}
	requireRefusal(t, httpAnswer{status: response.StatusCode, header: response.Header, body: body}, http.StatusServiceUnavailable, "NOT_READY")
	if !response.Close {
		t.Error("the shutdown refusal kept its connection available for another request")
	}

	pipe.resume(t, p)
	p.WaitExit(t, "SIGTERM, once its standard error was read again")
	testwait.Receive(t, "the end of Dispatch's standard error", pipe.copied)
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
	for _, line := range []lineWant{
		logLine("dispatch: GitHub could not say whether a recorded result's commit is held", "repo", "acme/widgets").at("INFO"),
		logLine("dispatch: shutting down").at("INFO"),
		logLine("dispatch: skip shutdown document settlement while cursor lock is held", "room", artifactID).at("WARNING"),
		logLine("dispatch: access lines abandoned at shutdown", "lines", fmt.Sprintf("%.0f", counted), "bound", accessDrainBound.String()).at("WARNING"),
	} {
		if !p.loggedLine(line) {
			t.Errorf("Dispatch's standard error lacks %s", line)
		}
	}
}

func TestABlockedLogPipeHoldsNoGitHubCall(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(time.Hour)
	_, base := newRateReadingGitHub(t, reset, reset, rateInstallation{id: 101, owner: "acme", repository: "acme/widgets",
		coreUsed: 1, coreLimit: 5000, graphQLUsed: 1, graphQLLimit: 5000,
		permissions: map[string]string{"contents": "read", "metadata": "read"}})
	stderr := &gatedWriter{gate: make(chan struct{}), log: &logtest.Buffer{}}
	t.Cleanup(stderr.open)
	state := &startupState{diagnostics: accesslog.NewLines(stderr, slog.NewTextHandler(stderr, nil), nil, queuedWriteCap, queuedByteCap)}
	counter := state.countGitHubCalls()
	client := rateReadingClient(t, base, githubapp.WithRateCounter(counter))
	testwait.Returns(t, "GitHub calls behind a checkpoint, with standard error held", func() {
		counter.ReceiptStream().Checkpoint()
		token, err := client.Token(githubrate.WithCaller(t.Context(), "api"), 101)
		if err != nil {
			t.Errorf("mint installation 101's token: %v", err)
			return
		}
		if _, status, _, err := client.GraphQL(t.Context(), token, "query { viewer { login } }", nil); err != nil || status != http.StatusOK {
			t.Errorf("query as no caller: status %d, %v", status, err)
		}
	})
	stderr.open()
	if abandoned := state.diagnostics.Close(time.Minute); abandoned != 0 {
		t.Errorf("the diagnostics queue abandoned %d lines once standard error took them, want none", abandoned)
	}

	var kinds, untagged []string
	written := stderr.log.String()
	for line := range strings.Lines(written) {
		var record struct {
			Severity string `json:"severity"`
			Message  string `json:"message"`
			Path     string `json:"path"`
			Kind     string `json:"kind"`
			Sequence int    `json:"sequence"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode a line of the diagnostics queue: %v: %q", err, line)
		}
		switch record.Message {
		case githubrate.UntaggedMsg:
			untagged = append(untagged, record.Severity+" "+record.Path)
		case githubrate.ReceiptMsg:
			kinds = append(kinds, record.Kind)
			if record.Sequence != len(kinds) {
				t.Errorf("receipt %d has sequence %d, want the order it was recorded in", len(kinds), record.Sequence)
			}
		}
	}
	if len(untagged) != 1 || !strings.HasPrefix(untagged[0], "WARNING ") || !strings.HasSuffix(untagged[0], "/graphql") {
		t.Errorf("the untagged calls logged %q, want one WARNING of the query", untagged)
	}
	if first := []string{"open", "checkpoint", "attempt", "answer"}; len(kinds) < len(first) || !slices.Equal(kinds[:len(first)], first) {
		t.Errorf("the receipts begin %q, want %q:\n%s", kinds, first, written)
	}
}

func TestASignalMovesTheLogToTheStopQueueBeforeItEndsTheWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		early bool
	}{
		{name: "before the log queues start", early: true},
		{name: "after they start"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			signals, signal := context.WithCancelCause(t.Context())
			defer signal(nil)
			work, cancelWork := context.WithCancelCause(context.Background())
			defer cancelWork(nil)
			var atEnd *accesslog.Lines
			state := &startupState{log: &switchedLines{}, met: metrics.New(), signals: signals}
			state.cancelWork = func(cause error) {
				atEnd = state.log.queue.Load()
				cancelWork(cause)
			}
			arrived := errors.New("a signal")
			if row.early {
				signal(arrived)
			}
			defer state.startLogLines()()
			if row.early && work.Err() == nil {
				t.Error("the start went on with its work after the signal")
			}
			signal(arrived)
			testwait.Receive(t, "the signal to end the server's work", work.Done())
			if atEnd != state.stopReport {
				t.Error("the work ended before the log moved to the stop queue")
			}
			if cause := context.Cause(work); cause != arrived {
				t.Errorf("the work ended because of %v, want the signal", cause)
			}
		})
	}
}

type slowWriter struct {
	log   *logtest.Buffer
	takes time.Duration
}

func (w slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.takes)
	return w.log.Write(p)
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestTheExitWritesTheWarnOfAStepThatItsLastWaitLeftHeld(t *testing.T) {
	log := &switchedLines{}
	logtest.SetDefault(t, slog.NewJSONHandler(log, nil))
	synctest.Test(t, func(t *testing.T) {
		written := &logtest.Buffer{}
		stderr := slowWriter{log: written, takes: 100 * time.Millisecond}
		outcomes := accesslog.NewLineCounter(metrics.New(), diagnosticLinesMetric, diagnosticLinesHelp)
		warn := slog.NewTextHandler(stderr, nil)
		exitDeadline := time.Now()
		state := &startupState{
			log:          log,
			stopping:     stopProgress{clock: clock.Real(), lastWait: exitDeadline.Add(lastWaitAfterExit)},
			diagnostics:  accesslog.NewLines(stderr, warn, outcomes, queuedWriteCap, queuedByteCap),
			stopReport:   accesslog.NewLines(stderr, warn, outcomes, queuedWriteCap, queuedByteCap),
			exitDeadline: exitDeadline,
		}
		log.queue.Store(state.stopReport)
		released := make(chan struct{})
		defer close(released)
		state.stopping.wait("the held step", func() { <-released })
		state.stopping.drain("log lines", state.closeLogLines)
		const held = "dispatch: exit before the kill with a step still held"
		if line := written.Lines(held); !strings.Contains(line, `"waits_for":"the held step"`) {
			t.Errorf("the exit wrote %q, want the WARN that names the held step", line)
		}
		if waited := time.Since(exitDeadline); waited > shutdownExitReserve-logExitMargin {
			t.Errorf("the exit ended %s after its deadline, want it within %s", waited, shutdownExitReserve-logExitMargin)
		}
	})
}

func TestAStopPastItsExitBudgetWaitsForNoBlockedLogLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		exitDeadline time.Duration
		waits        time.Duration
	}{
		{name: "all its budget left", exitDeadline: 25 * time.Second, waits: 5 * time.Second},
		{name: "at its exit deadline", waits: 4500 * time.Millisecond},
		{name: "past its exit budget", exitDeadline: -5 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				stderr := &gatedWriter{gate: make(chan struct{}), log: &logtest.Buffer{}}
				defer stderr.open()
				registry := metrics.New()
				outcomes := accesslog.NewLineCounter(registry, diagnosticLinesMetric, diagnosticLinesHelp)
				warn := slog.NewTextHandler(stderr, nil)
				began := time.Now()
				state := &startupState{
					log:          &switchedLines{},
					diagnostics:  accesslog.NewLines(stderr, warn, outcomes, queuedWriteCap, queuedByteCap),
					stopReport:   accesslog.NewLines(stderr, warn, outcomes, queuedWriteCap, queuedByteCap),
					exitDeadline: began.Add(row.exitDeadline),
				}
				for _, lines := range []*accesslog.Lines{state.diagnostics, state.stopReport} {
					_, _ = lines.Write([]byte("level=WARN msg=blocked\n"))
				}
				state.closeLogLines()
				if waited := time.Since(began); waited != row.waits {
					t.Errorf("the exit waited %s for its blocked lines, want %s", waited, row.waits)
				}
				abandoned := diagnosticLinesMetric + `{outcome="` + accesslog.LineAbandoned + `"}`
				if text := string(registry.Text(diagnosticLinesMetric)); metricSample(t, text, abandoned) != 2 {
					t.Errorf("the exit did not count its two blocked lines abandoned:\n%s", text)
				}
			})
		})
	}
}

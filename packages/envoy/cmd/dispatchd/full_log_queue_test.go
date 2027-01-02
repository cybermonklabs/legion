package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	droppedDiagnosticLines        = diagnosticLinesMetric + `{outcome="` + accesslog.LineDropped + `"}`
	sendNotificationsDispatchLogs = `select pg_notify('dispatch_test_hooks', n::text) from generate_series(1, 1024) n`
)

func refuseEveryNewProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_project() returns trigger language plpgsql as $$ begin raise exception 'the test refuses every new project'; end $$;
		create trigger refuse_project before insert on projects for each row execute function refuse_project()`); err != nil {
		t.Fatalf("refuse every new project: %v", err)
	}
}

type offeredWrites struct {
	mu      sync.Mutex
	log     io.Writer
	texts   []string
	slowest time.Duration
}

func (o *offeredWrites) Write(text []byte) (int, error) {
	o.mu.Lock()
	o.texts = append(o.texts, string(text))
	o.mu.Unlock()
	began := time.Now()
	n, err := o.log.Write(text)
	took := time.Since(began)
	o.mu.Lock()
	o.slowest = max(o.slowest, took)
	o.mu.Unlock()
	return n, err
}

func (o *offeredWrites) slowestWrite() time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.slowest
}

func (o *offeredWrites) read(t *testing.T, registry *metrics.Registry) (texts []string, dropped int) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.texts), int(metricSample(t, string(registry.Text(diagnosticLinesMetric)), droppedDiagnosticLines))
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) and holds each log write to one second on the wall clock.
func TestAFullLogQueueHoldsNoRequest(t *testing.T) {
	const queued = 2
	database := storetest.Open(t)
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_NATS_DISABLED": "1"})))
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	reader, stderr := io.Pipe()
	outcomes := accesslog.NewLineCounter(registry, diagnosticLinesMetric, diagnosticLinesHelp)
	lines := accesslog.NewLines(stderr, slog.NewTextHandler(stderr, nil), outcomes, queued, queuedByteCap)
	log := &switchedLines{direct: stderr}
	log.queue.Store(lines)
	offered := &offeredWrites{log: log}
	t.Cleanup(accesslog.SetOutput(io.Discard))

	mux := http.NewServeMux()
	mux.Handle("/", routerFor(t, boot, routes.AppContextOptions{Store: database}))
	mux.HandleFunc("/panic", func(http.ResponseWriter, *http.Request) { panic("before the header") })
	mux.HandleFunc("/committed-panic", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "partial")
		_ = http.NewResponseController(w).Flush()
		panic("after the header")
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = (&startupState{met: registry}).httpServer(mux, nil)
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		_ = reader.Close()
		lines.Close(time.Minute)
	})
	send := func(ctx context.Context, method, path, body string) (status int, err error) {
		request, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			return 0, err
		}
		request.Header = asUser(dispatchTestLogin)
		request.Header.Set("Content-Type", "application/json")
		response, err := server.Client().Do(request)
		if err != nil {
			return 0, err
		}
		defer func() { _ = response.Body.Close() }()
		_, err = io.Copy(io.Discard, response.Body)
		return response.StatusCode, err
	}
	if status, err := send(testwait.Context(t), http.MethodPost, "/api/v1/projects", `{"key":"FULL","name":"A full log queue"}`); err != nil || status != http.StatusCreated {
		t.Fatalf("create the project of the searchable write: %d, %v", status, err)
	}
	refuseEveryNewProject(t, database)
	logtest.SetDefault(t, slog.NewTextHandler(offered, nil))

	_, _ = io.WriteString(lines, "the write that the blocked output holds\n")
	if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
		t.Fatalf("read the start of the held write: %v", err)
	}
	for range queued + 1 {
		_, _ = io.WriteString(lines, "a write that fills the queue\n")
	}
	before, droppedBefore := offered.read(t, registry)

	const within = time.Second
	for _, request := range []struct {
		name, method, path, body string
		status                   int
		cut                      bool
		logs                     string
	}{
		{"an API handler's error", http.MethodPost, "/api/v1/projects", `{"key":"NONE","name":"Refused"}`, http.StatusInternalServerError, false, `level=ERROR msg="dispatch: API handler failed"`},
		{"a panic before the header", http.MethodGet, "/panic", "", http.StatusInternalServerError, false, `level=ERROR msg="dispatch: a handler panicked"`},
		{"a panic after the header", http.MethodGet, "/committed-panic", "", http.StatusAccepted, true, `level=ERROR msg="dispatch: a handler panicked"`},
		{"a searchable write", http.MethodPost, "/api/v1/issues", `{"project":"FULL","title":"A write that logs its commit"}`, http.StatusCreated, false, store.SearchWriteCommittedLine},
	} {
		t.Run(request.name, func(t *testing.T) {
			earlier, _ := offered.read(t, registry)
			answering := testwait.Context(t)
			var both sync.WaitGroup
			both.Go(func() {
				if status, err := send(answering, http.MethodGet, "/api/v1/projects", ""); err != nil || status != http.StatusOK {
					t.Errorf("the read beside it: status %d, %v; want 200 while the log output is held", status, err)
				}
			})
			both.Go(func() {
				status, err := send(answering, request.method, request.path, request.body)
				if status != request.status || (err != nil) != request.cut || answering.Err() != nil {
					t.Errorf("with the log queue full: status %d, %v; want %d while the log output is held, with its body cut: %t", status, err, request.status, request.cut)
				}
			})
			both.Wait()
			texts, _ := offered.read(t, registry)
			if own := strings.Join(texts[len(earlier):], ""); !strings.Contains(own, request.logs) {
				t.Errorf("it offered the default logger %q, want a line with %s", own, request.logs)
			}
			if slowest := offered.slowestWrite(); slowest > within {
				t.Errorf("a log write held its request %s, want at most %s", slowest, within)
			}
		})
	}

	after, droppedAfter := offered.read(t, registry)
	if droppedBefore == 0 || droppedAfter-droppedBefore != len(after)-len(before) {
		t.Errorf("the full queue counted %d dropped writes and then %d more, want at least 1 and then each of the %d offered:\n%s",
			droppedBefore, droppedAfter-droppedBefore, len(after)-len(before), strings.Join(after[len(before):], ""))
	}
}

//nolint:paralleltest // it replaces the process's standard error (os.Stderr) and the access line's output (accesslog.SetOutput).
func TestEachLogQueueNamesItselfInItsWarn(t *testing.T) {
	for _, queue := range []struct {
		name  string
		lines func(state *startupState) *accesslog.Lines
	}{
		{"diagnostic", func(state *startupState) *accesslog.Lines { return state.diagnostics }},
		{"stop-report", func(state *startupState) *accesslog.Lines { return state.stopReport }},
		{"access", func(state *startupState) *accesslog.Lines { return state.accessLines }},
	} {
		t.Run(queue.name, func(t *testing.T) {
			stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stderr.Close() })
			t.Cleanup(accesslog.SetOutput(io.Discard))
			saved := os.Stderr
			t.Cleanup(func() { os.Stderr = saved })
			os.Stderr = stderr

			state := &startupState{met: metrics.New(), log: &switchedLines{direct: io.Discard}, signals: context.Background()}
			closeLogLines, closeAccessLines := state.startLogLines(), state.startAccessLines()
			_, _ = queue.lines(state).Write(make([]byte, queuedByteCap+1))
			closeAccessLines()
			closeLogLines()

			written, err := os.ReadFile(stderr.Name())
			if err != nil {
				t.Fatal(err)
			}
			const warn = `,"severity":"WARNING","message":"dispatch: a full queue dropped log writes","queue":"`
			want := warn + queue.name + `","dropped":1}` + "\n"
			if strings.Count(string(written), warn) != 1 || strings.Count(string(written), want) != 1 {
				t.Errorf("standard error lacks one such line alone, which ends with %q:\n%s", want, written)
			}
		})
	}
}

//nolint:paralleltest // it holds each answer to two seconds on the wall clock, a bound that the load of parallel tests could break.
func TestAFullLogPipeHoldsNoFailedWrite(t *testing.T) {
	const failures = 10
	const project = `{"key":"NONE","name":"Refused"}`
	pipe := newFillablePipe(t)
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Stderr: pipe.write})
	pipe.follow(p)
	p.waitHealthy(t)
	refuseEveryNewProject(t, database)
	p.call(t, http.MethodPost, "/api/v1/projects", project, http.StatusInternalServerError)
	p.awaitLoggedLine(t, logLine("dispatch: API handler failed"))

	pipe.block(t)
	if err := pipe.closeFiller(); err != nil {
		t.Fatalf("close Dispatch's standard-error filler: %v", err)
	}
	filling, cancelFilling := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancelFilling()
	dropped := func() float64 { return metricSample(t, scrapeMetrics(t, p), droppedDiagnosticLines) }
	for dropped() == 0 {
		if _, err := database.Pool.Exec(filling, sendNotificationsDispatchLogs); err != nil {
			t.Errorf("send Dispatch notifications it logs, until its log queue drops one: %v", err)
			break
		}
	}
	last := 0.0
	before := testwait.Until(t, "the count of dropped lines to stay the same between two reads", func() (float64, bool) {
		previous := last
		last = dropped()
		return last, last == previous
	})

	answering, cancelAnswering := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancelAnswering()
	var requests sync.WaitGroup
	for range failures {
		requests.Go(func() {
			answer, err := p.trySendWithin(answering, http.MethodPost, "/api/v1/projects", project, asUser(dispatchTestLogin))
			if err != nil || answer.status != http.StatusInternalServerError {
				t.Errorf("a refused write with the log pipe full answered %s (%v), want 500 within 2s", answer, err)
			}
		})
	}
	requests.Go(func() {
		answer, err := p.trySendWithin(answering, http.MethodGet, "/api/v1/projects", "", asUser(dispatchTestLogin))
		if err != nil || answer.status != http.StatusOK {
			t.Errorf("a read with the log pipe full answered %s (%v), want 200 within 2s", answer, err)
		}
	})
	requests.Wait()
	if rise := dropped() - before; rise < failures {
		t.Errorf("%d refused writes with the log queue full raised %s by %.0f, want at least one each", failures, droppedDiagnosticLines, rise)
	}

	pipe.resume(t, p)
	p.awaitLoggedLine(t, logLine("dispatch: a full queue dropped log writes", "queue", "diagnostic"))
}

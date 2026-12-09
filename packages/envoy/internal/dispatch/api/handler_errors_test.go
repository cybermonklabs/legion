package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closedByClientLine is the one line accesslog.ClosedByClient writes for a request its client
// closed.
const closedByClientLine = `level=DEBUG msg="dispatch: request closed by its client"`

// captureDebugLog is captureLog with debug lines kept, so a test reads the closed request's line.
func captureDebugLog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logged
}

// handlerErrorLines are the lines a buffer holds that writeHandlerError wrote for a failure: the
// closed request's debug line, writeHandlerError's own ERROR line, and any ERROR line naming a
// cancel.
func handlerErrorLines(logged *logBuffer) (closed, failures []string) {
	for _, line := range strings.Split(logged.String(), "\n") {
		switch {
		case strings.Contains(line, closedByClientLine):
			closed = append(closed, line)
		case strings.Contains(line, "level=ERROR") &&
			(strings.Contains(line, `msg="dispatch: API handler failed"`) || strings.Contains(line, "context canceled")):
			failures = append(failures, line)
		}
	}
	return closed, failures
}

// boundEndedLine is the one line writeHandlerError writes for a call a bound of the server's
// ended (endedWithACancelledContext): a WARN line naming the bound, and nothing of the error.
const boundEndedLine = `level=WARN msg="dispatch: API call ended by a bound of the server's"`

// boundEndedLines are the lines a buffer holds that writeHandlerError wrote for a call a bound of
// the server's ended, in order.
func boundEndedLines(logged *logBuffer) []string {
	return strings.FieldsFunc(logged.Lines(boundEndedLine), func(r rune) bool { return r == '\n' })
}

func errorLines(logged *logBuffer) []string {
	return errorLinesIn(logged.String())
}

// errorLinesIn are logged's level=ERROR lines in order, whoever wrote them, without line feeds.
func errorLinesIn(logged string) []string {
	var lines []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, "level=ERROR") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

// routeLines are the request lines a buffer holds for method and route.
func routeLines(t *testing.T, logged *logBuffer, method, route string) []string {
	t.Helper()
	var lines []string
	for _, line := range accessLines(t, logged) {
		if strings.Contains(line, " method="+method+" ") && strings.Contains(line, " route="+route+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// oneRouteLine is the one request line logged holds for method and route; any other count fails t.
func oneRouteLine(t *testing.T, logged *logBuffer, method, route string) string {
	t.Helper()
	named := routeLines(t, logged, method, route)
	if len(named) != 1 {
		t.Fatalf("%d access-log lines name %s %s, want 1:\n%s",
			len(named), method, route, strings.Join(accessLines(t, logged), "\n"))
	}
	return named[0]
}

// A search whose client closes it while its meaning statement waits, as the web bar closes each
// search it replaces while a person types, is no server fault: its request line reads 499, it
// writes one debug line and no level=ERROR line, nor the WARN line of a bound of the server's,
// and it is answered 503 DOC_SERVICE_UNAVAILABLE, the refusal of a call the server could not serve
// in time (endedWithACancelledContext), which a client still reading takes for the failure it is,
// retryable as a 500 is not.
// The line names the search's key and shape, noted before the statement ran. The statement waits
// on embeddings, which the test holds (holdMeaningStatements), so the close lands while the
// statement runs, which is when the bar's did.
func TestASearchItsClientClosedIsLoggedAs499(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "CLOSED", title, spec)
	processAllPending(t, database, embedder)
	// The query shares no word with the issue, so the hit came from the meaning statement: that is
	// the statement the closed search below waits in.
	if healthy := searchResponse(t, handler, "q=wibbleflorp"); healthy.Degraded != "" || len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
		t.Fatalf("search before the hold = %+v, want the issue %s found by meaning", healthy, issue.Key)
	}

	logged := captureDebugLog(t)
	release := holdMeaningStatements(t, database)
	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		handler.ServeHTTP(response, aliceSearch(ctx, "/api/v1/search", "q=wibbleflorp"))
	}()
	testwait.Until(t, "the search's meaning statement to wait on embeddings", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(context.Background(), database, "%embeddings%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	closeClient()
	testwait.Receive(t, "the closed search's handler to return", served)
	release()

	lines := routeLines(t, logged, http.MethodGet, "/api/v1/search")
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)) {
		t.Fatalf("request lines %q, want one with status=%d", lines, accesslog.StatusClientClosed)
	}
	shape, _ := horizontest.Field(lines[0], "search_shape")
	if _, keyed := horizontest.Field(lines[0], "search_key"); !keyed || shape != "meaning-every" {
		t.Errorf("the closed search's line names no search_key or no search_shape=meaning-every: %s", lines[0])
	}
	if faults := errorLines(logged); len(faults) != 0 {
		t.Errorf("a search its client closed wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	if closed, _ := handlerErrorLines(logged); len(closed) != 1 {
		t.Errorf("logged %q, want one debug line for a request its client closed", closed)
	}
	if warned := boundEndedLines(logged); len(warned) != 0 {
		t.Errorf("a search its client closed was logged as a call a bound of the server's ended:\n%s", strings.Join(warned, "\n"))
	}
	requireDocServiceUnavailable(t, "a search its own client closed", response)
}

// A cancel the client did not cause leaves the request's own context live, so writeHandlerError
// still answers it 500 with its ERROR line and the request line reads 500: a handler's context
// the server cancelled, a handler's own deadline, and a failure of the handler's own after its
// client closed, which is no cancel at all. A request its own client closed is the one that reads
// 499 with the debug line in place of the ERROR line, and is answered 503
// DOC_SERVICE_UNAVAILABLE, since its error is its own context's end (endedWithACancelledContext).
// A call that a bound of the server's own ended - the shutdown, a keyed run's limit, the
// whole-write bound - is answered that 503 too, and its request line reads 503, so its one WARN
// line, naming the bound and nothing of the error, is what tells it from a failed room; the
// request its client closed writes none.
// Each request is served through the line's recorder and the compression layer, as a route's
// error is, so the walk to the recorder crosses a layer, with and without a body being compressed.
func TestAServerCancelStillAnswers500WithItsErrorLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	shutDown, shut := context.WithCancel(context.Background())
	shut()
	for _, test := range []struct {
		name string
		// closed is whether the request's own context, the one net/http cancels when its client
		// goes, has ended by the time the handler fails.
		closed bool
		err    error
		// fault is whether the failure is a server fault: line 500, its ERROR line and the answer
		// 500 INTERNAL, against line 499, the debug line and the answer 503
		// DOC_SERVICE_UNAVAILABLE.
		fault bool
		// served is the server that answers the failure; nil is one whose lifetime is live.
		served *server
		// call is the context the handler fails on, made from the request's; nil is the
		// request's own.
		call func(request context.Context) context.Context
		// bound is the bound of the server's own that ended the call, which the WARN line names:
		// line 503, that WARN line and the answer 503 DOC_SERVICE_UNAVAILABLE.
		bound callEnd
	}{
		{name: "the server cancelled the handler's context", err: fmt.Errorf("list projects: %w", context.Canceled), fault: true},
		{name: "the handler's own deadline passed", err: fmt.Errorf("list projects: %w", context.DeadlineExceeded), fault: true},
		{name: "a failure of its own after its client closed it", closed: true, err: errors.New("list projects: connection refused"), fault: true},
		{name: "its client closed it", closed: true, err: fmt.Errorf("list projects: %w", context.Canceled)},
		{
			name: "the server is shutting down", err: fmt.Errorf("list projects: %w", context.Canceled),
			served: &server{lifetime: shutDown}, bound: callShutdown,
		},
		{
			// The keyed layer hands its handler the request on the run's own context, which
			// keeps the request's values, carries the run's claim and ends at the run's limit.
			name: "a keyed run's limit passed", err: fmt.Errorf("list projects: %w", context.DeadlineExceeded),
			call: func(request context.Context) context.Context {
				run, stop := context.WithTimeout(context.WithoutCancel(request), 0)
				t.Cleanup(stop)
				return context.WithValue(run, requestKeyClaimKey{}, requestKeyClaim{})
			},
			bound: callKeyedRunLimit,
		},
		{
			// Taken past the bound by its mark rather than by the clock, as the write-bound tests
			// take theirs (docs.CallerRequestSinceForTest).
			name: "the whole-write bound passed", err: fmt.Errorf("list projects: %w", context.DeadlineExceeded),
			call: func(request context.Context) context.Context {
				return docs.CallerRequestSinceForTest(request, docs.WriteRequestBound)
			},
			bound: callWriteBound,
		},
	} {
		for _, encoding := range []string{"gzip", ""} {
			t.Run(fmt.Sprintf("%s, Accept-Encoding %q", test.name, encoding), func(t *testing.T) {
				logged := captureDebugLog(t)
				ctx, closeRequest := context.WithCancel(context.Background())
				defer closeRequest()
				served := test.served
				if served == nil {
					served = &server{}
				}
				handler := accesslog.HandlerFunc("/api/v1/projects", compressAnswers(func(w http.ResponseWriter, r *http.Request) {
					if test.closed {
						closeRequest()
					}
					if test.call != nil {
						r = r.WithContext(test.call(r.Context()))
					}
					served.writeHandlerError(w, r, test.err)
				}))
				request := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil).WithContext(ctx)
				if encoding != "" {
					request.Header.Set("Accept-Encoding", encoding)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)

				want, answered, code := http.StatusInternalServerError, http.StatusInternalServerError, apicode.InternalError.V1Name()
				switch {
				case test.bound != callLive:
					want, answered, code = http.StatusServiceUnavailable, http.StatusServiceUnavailable, apicode.DocServiceUnavailable.V1Name()
				case !test.fault:
					want, answered, code = accesslog.StatusClientClosed, http.StatusServiceUnavailable, apicode.DocServiceUnavailable.V1Name()
				}
				if lines := accessLines(t, logged); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" status=%d ", want)) {
					t.Errorf("request lines %q, want one with status=%d", lines, want)
				}
				if response.Code != answered || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
					t.Errorf("answered %d %q, want %d %s", response.Code, response.Body.String(), answered, code)
				}
				closed, failures := handlerErrorLines(logged)
				warned := boundEndedLines(logged)
				switch {
				case test.bound != callLive:
					if len(failures) != 0 || len(closed) != 0 || len(warned) != 1 || !strings.Contains(warned[0], fmt.Sprintf(" bound=%q", test.bound)) {
						t.Errorf("logged %q, %q and %q, want no ERROR line, no closed-request line and one WARN line naming %q", failures, closed, warned, test.bound)
					}
					if len(warned) == 1 && strings.Contains(warned[0], "list projects") {
						t.Errorf("the WARN line carries the error: %s", warned[0])
					}
				case test.fault:
					if len(failures) != 1 || len(closed) != 0 || len(warned) != 0 {
						t.Errorf("logged %q, %q and %q, want one ERROR line, no closed-request line and no WARN line", failures, closed, warned)
					}
				default:
					if len(failures) != 0 || len(closed) != 1 || len(warned) != 0 {
						t.Errorf("logged %q, %q and %q, want no ERROR line, one debug line for a request its client closed and no WARN line", failures, closed, warned)
					}
				}
			})
		}
	}
}

// A keyed write runs its handler on a context its client's close does not end
// (context.WithoutCancel in keyedWrites), so a client that closes while the write waits leaves it
// to finish: the write commits, its key stores the answer, which a repeat under the key is
// replayed, and the request line keeps the 201 the write answered, with no level=ERROR line from
// the close. The insert waits on a lock this test holds on projects, so the close lands while the
// write runs.
func TestAKeyedWriteItsClientClosedFinishesWithNoErrorLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	handler, database := newTestHandlerWithStore(t)
	logged := captureDebugLog(t)
	lock, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock's transaction: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(t.Context(), `lock table projects in access exclusive mode`); err != nil {
		t.Fatalf("lock projects: %v", err)
	}

	const key, body = "keyed-client-closed", `{"key":"KEYED","name":"Keyed"}`
	keyedCreate := func(ctx context.Context) *http.Request {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/projects", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return request
	}
	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		handler.ServeHTTP(response, keyedCreate(ctx))
	}()
	testwait.Until(t, "the keyed write's insert to wait on the lock", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(context.Background(), database, "%insert into projects%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	closeClient()
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	testwait.Receive(t, "the keyed write's handler to return", served)

	if response.Code != http.StatusCreated {
		t.Fatalf("the keyed write answered %d %s, want the 201 of the write it ran to its end", response.Code, response.Body.String())
	}
	var stored int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from projects where key = 'KEYED'`).Scan(&stored); err != nil {
		t.Fatalf("count the project: %v", err)
	}
	if stored != 1 {
		t.Fatalf("the keyed write stored %d projects, want the 1 it committed", stored)
	}
	lines := routeLines(t, logged, http.MethodPost, "/api/v1/projects")
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" status=%d ", http.StatusCreated)) {
		t.Errorf("request lines %q, want one with the write's status=%d", lines, http.StatusCreated)
	}
	if faults := errorLines(logged); len(faults) != 0 {
		t.Errorf("a keyed write its client closed wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}

	repeat := httptest.NewRecorder()
	handler.ServeHTTP(repeat, keyedCreate(context.Background()))
	if repeat.Code != http.StatusCreated || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || repeat.Body.String() != response.Body.String() {
		t.Fatalf("the repeat under the key answered %d %s (%s: %q), want the stored 201 replayed",
			repeat.Code, repeat.Body.String(), contracts.IdempotencyReplayedHeader, repeat.Header().Get(contracts.IdempotencyReplayedHeader))
	}
}

// No line a request writes carries a value of a header that names its caller: the header
// identity's email, a bearer token, a cookie. The header identity's case is the one that writes
// an ERROR line: its email holds a NUL, which the people table refuses, so the person's record
// fails and writeHandlerError logs that failure, the path CodeQL's go/clear-text-logging traced
// from the header to the ERROR line. The bearer's and the cookie's are refused 401 with the
// request line alone. Each case first finds its request line, so a run that logged nothing
// cannot pass.
func TestARequestLogsNoValueOfAHeaderThatNamesItsCaller(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	const canary = "c4815-credential-canary"
	handler, _ := newTestHandlerWithStore(t)
	for _, test := range []struct {
		name, header, value string
		// failed is whether the request fails with 500 and its ERROR line.
		failed bool
	}{
		{name: "the header identity's email", header: "X-Dispatch-User", value: canary + "\x00@example.com", failed: true},
		{name: "a bearer token", header: "Authorization", value: "Bearer dsp_" + canary},
		{name: "a session cookie", header: "Cookie", value: "dispatch_session=" + canary},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := captureDebugLog(t)
			request := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
			request.Header.Set(test.header, test.value)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if lines := accessLines(t, logged); len(lines) != 1 || !strings.Contains(lines[0], " route=/api/v1/projects ") {
				t.Fatalf("request lines %q, want the request's one line", lines)
			}
			_, failures := handlerErrorLines(logged)
			if test.failed && (response.Code != http.StatusInternalServerError || len(failures) != 1) {
				t.Fatalf("answered %d and logged %q, want 500 and its one ERROR line", response.Code, failures)
			}
			if !test.failed && response.Code != http.StatusUnauthorized {
				t.Fatalf("answered %d %q, want 401", response.Code, response.Body.String())
			}
			for _, line := range strings.Split(logged.String(), "\n") {
				if strings.Contains(line, canary) {
					t.Errorf("a log line carries the %s header's value: %q", test.header, line)
				}
			}
		})
	}
}

package accesslog

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lockedBuffer = logtest.Buffer

func capture(t *testing.T) *lockedBuffer {
	t.Helper()
	logged := &lockedBuffer{}
	t.Cleanup(SetOutput(logged))
	return logged
}

func line(t *testing.T, logged *lockedBuffer) string {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return lines[0]
}

func TestTheLinesReaderMatchesTheLinesMessage(t *testing.T) {
	if accesslogtest.Message != Message {
		t.Fatalf("accesslogtest.Message = %q, want accesslog.Message %q", accesslogtest.Message, Message)
	}
}

func carries(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		key, value, _ := strings.Cut(w, "=")
		if field := accesslogtest.Field(got, key); field != value {
			t.Errorf("access-log line %q has %s = %q, want %q", got, key, field, value)
		}
	}
}

func members(t *testing.T, line string) map[string]any {
	t.Helper()
	var read map[string]any
	if err := json.Unmarshal([]byte(line), &read); err != nil {
		t.Fatalf("access-log line %q is no JSON object: %v", line, err)
	}
	return read
}

func memberOrder(t *testing.T, line string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("access-log line %q does not open an object: %v %v", line, token, err)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatalf("access-log line %q: %v", line, err)
		}
		keys = append(keys, key.(string))
		if _, err := decoder.Token(); err != nil {
			t.Fatalf("access-log line %q: the value of %q: %v", line, key, err)
		}
	}
	return keys
}

func TestAPanickingHandlerStillWritesItsLine(t *testing.T) {
	logged := capture(t)
	handler := Handler("/api/v1/artifacts/{id}/files", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindUser, "alice")
		_, _ = w.Write([]byte("partial"))
		panic(http.ErrAbortHandler)
	}), nil)
	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Fatalf("the panic reaching net/http = %v, want http.ErrAbortHandler", recovered)
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/x/files", nil))
	}()
	carries(t, line(t, logged), `caller_kind=user`, `caller=alice`, `status=200`, `bytes=7`, `aborted=true`)
}

func TestAHandlerThatPanicsBeforeWritingIsLoggedAsA500(t *testing.T) {
	logged := capture(t)
	handler := Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), nil)
	func() {
		defer func() { _ = recover() }()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	}()
	carries(t, line(t, logged), `status=500`, `aborted=true`)
}

func TestACompletedRequestIsNotMarkedAborted(t *testing.T) {
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	if got := line(t, logged); strings.Contains(got, `"aborted"`) {
		t.Fatalf("access-log line %q is marked aborted", got)
	}
}

func TestARequestThatWaitsOnNothingWritesItsTimingsAsZero(t *testing.T) {
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSharedToken, "")
		Note(r.Context(), KindSession, "session-0123456789abcdef")
		_, _ = w.Write([]byte("hello"))
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	got := line(t, logged)
	if read := accesslogtest.Timings(t, got); read != [4]int64{} {
		t.Fatalf("a request that waited on nothing wrote db_ms, db_calls, db_wait_ms and roster_wait_ms %v, want all 0", read)
	}
	carries(t, got, "bytes=5", "db_ms=0", "db_calls=0", "db_wait_ms=0", "roster_wait_ms=0", "horizon_wait_ms=0", "github_calls=0", "credential=shared-token")
}

func TestTheLineSumsWhatItsTimingWasGivenFromEveryGoroutine(t *testing.T) {
	logged := capture(t)
	if TimingOf(context.Background()) != nil {
		t.Fatal("a context no request made has a Timing")
	}
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if TimingOf(Detached(r.Context())) != nil {
			t.Error("a detached context has its request's Timing")
		}
		var adds sync.WaitGroup
		for range 8 {
			adds.Go(func() {
				timing := TimingOf(r.Context())
				timing.AddDatabase(1500*time.Microsecond, 2)
				timing.AddPoolWait(1250 * time.Microsecond)
				timing.AddRosterWait(750 * time.Microsecond)
				timing.AddHorizonWait(250 * time.Microsecond)
				timing.AddAccessCheck(500 * time.Microsecond)
			})
		}
		adds.Wait()
		TimingOf(Detached(r.Context())).AddDatabase(time.Second, 1)
		TimingOf(Detached(r.Context())).AddAccessCheck(time.Second)
		TimingOf(context.Background()).AddAccessCheck(time.Second)
		TimingOf(context.Background()).AddRosterWait(time.Second)
		TimingOf(context.Background()).AddHorizonWait(time.Second)
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	got := line(t, logged)
	if read, want := accesslogtest.Timings(t, got), [4]int64{12, 16, 10, 6}; read != want {
		t.Fatalf("db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want %v", read, want)
	}
	carries(t, got, "horizon_wait_ms=2", "access_check_ms=4", "access_check_ns=4000000")
}

type unwrapping struct{ http.ResponseWriter }

func (u unwrapping) Unwrap() http.ResponseWriter { return u.ResponseWriter }

type hiding struct{ http.ResponseWriter }

func TestARequestItsClientClosedIsLoggedAs499(t *testing.T) {
	for _, test := range []struct {
		name   string
		end    func(ctx context.Context) context.Context
		wrap   func(http.ResponseWriter) http.ResponseWriter
		marked bool
	}{
		{name: "its client closed it, through a layer that unwraps", end: func(ctx context.Context) context.Context {
			closed, closeClient := context.WithCancel(ctx)
			closeClient()
			return closed
		}, wrap: func(w http.ResponseWriter) http.ResponseWriter { return unwrapping{w} }, marked: true},
		{name: "its context is live", end: func(ctx context.Context) context.Context { return ctx },
			wrap: func(w http.ResponseWriter) http.ResponseWriter { return unwrapping{w} }},
		{name: "its context reached a deadline", end: func(ctx context.Context) context.Context {
			ended, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
			t.Cleanup(cancel)
			return ended
		}, wrap: func(w http.ResponseWriter) http.ResponseWriter { return unwrapping{w} }},
		{name: "its context ended at the read deadline", end: func(ctx context.Context) context.Context {
			ended, cancel := context.WithCancelCause(ctx)
			cancel(ErrReadDeadline)
			return ended
		}, wrap: func(w http.ResponseWriter) http.ResponseWriter { return unwrapping{w} }},
		{name: "its client closed it, behind a layer that hides the recorder", end: func(ctx context.Context) context.Context {
			closed, closeClient := context.WithCancel(ctx)
			closeClient()
			return closed
		}, wrap: func(w http.ResponseWriter) http.ResponseWriter { return hiding{w} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := capture(t)
			marked := false
			response := httptest.NewRecorder()
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				marked = MarkClosedByClient(test.wrap(w))
				w.WriteHeader(http.StatusInternalServerError)
			}), nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(test.end(context.Background())))
			if marked != test.marked {
				t.Errorf("MarkClosedByClient = %v, want %v", marked, test.marked)
			}
			want := "status=500"
			if test.marked {
				want = "status=499"
			}
			carries(t, line(t, logged), want)
			if response.Code != http.StatusInternalServerError {
				t.Errorf("the client was sent %d, want the 500 the handler wrote", response.Code)
			}
		})
	}
}

type observedAnswer struct {
	http.ResponseWriter
	answer *AnswerObservation
}

func (o observedAnswer) AnswerObservation() *AnswerObservation { return o.answer }

func (o observedAnswer) BeginLastFlush() {}

// TestTheRowReadsTheAnswersOneOutcome records each row's outcomes on the answer of a request its
// client closed, in the row's order, a ClientClosed step being the handler's MarkClosedByClient
// and a statementEnded step the store's MarkClientEnded, and reads the line: the outcome that ranks
// highest names it, a recovered panic's 500, then a deadline cut, then the boundary's abort of a
// panic after commitment, then the read deadline's 503, then the client's close, then a plain
// abort. A mark after an outcome that outranks it reports false.
//
//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestTheRowReadsTheAnswersOneOutcome(t *testing.T) {
	const statementEnded Outcome = 255
	cut := []string{"status=200", "cut=write_deadline", "aborted=true"}
	for _, row := range []struct {
		name   string
		steps  []Outcome
		marked bool
		status int
		panics bool
		want   []string
		lacks  []string
		code   string
	}{
		{"a deadline cut after a client-close mark", []Outcome{ClientClosed, DeadlineCut}, true, http.StatusOK, false, cut, nil, "5xx"},
		{"a client-close mark after a deadline cut", []Outcome{DeadlineCut, ClientClosed}, false, http.StatusOK, false, cut, nil, "5xx"},
		{"a recovered panic's 500 after a client-close mark", []Outcome{ClientClosed, Panic500}, true, http.StatusInternalServerError, false, []string{"status=500", "aborted=true"}, []string{"cut"}, "5xx"},
		{"a recovered panic's 500 whose answer is then cut", []Outcome{Panic500, DeadlineCut}, false, http.StatusInternalServerError, false, []string{"status=500", "aborted=true"}, []string{"cut"}, "5xx"},
		{"a panic after commitment after a client-close mark", []Outcome{ClientClosed, PanicAborted}, true, http.StatusOK, true, []string{"status=200", "aborted=true"}, []string{"cut"}, "5xx"},
		{"a panic after commitment after a deadline cut", []Outcome{DeadlineCut, PanicAborted}, false, http.StatusOK, true, cut, nil, "5xx"},
		{"an abort panic after a client-close mark", []Outcome{ClientClosed, Aborted}, true, http.StatusOK, true, []string{"status=499"}, []string{"aborted", "cut"}, "4xx"},
		{"a client-close mark after a failed write", []Outcome{Aborted, ClientClosed}, true, http.StatusOK, false, []string{"status=499"}, []string{"aborted", "cut"}, "4xx"},
		{"a failed write alone", []Outcome{Aborted}, false, http.StatusOK, false, []string{"status=200", "aborted=true"}, []string{"cut"}, "5xx"},
		{"a read-deadline cut", []Outcome{ReadDeadline}, false, http.StatusServiceUnavailable, false, []string{"status=503", "cut=read_deadline"}, []string{"aborted"}, "5xx"},
		{"a read-deadline cut after a client-close mark", []Outcome{ClientClosed, ReadDeadline}, true, http.StatusServiceUnavailable, false, []string{"status=503", "cut=read_deadline"}, []string{"aborted"}, "5xx"},
		{"a client-close mark after a read-deadline cut", []Outcome{ReadDeadline, ClientClosed}, false, http.StatusServiceUnavailable, false, []string{"status=503", "cut=read_deadline"}, []string{"aborted"}, "5xx"},
		{"a recovered panic's 500 after a read-deadline cut", []Outcome{ReadDeadline, Panic500}, false, http.StatusInternalServerError, false, []string{"status=500", "aborted=true"}, []string{"cut"}, "5xx"},
		{"a statement that the client's close ended", []Outcome{statementEnded}, false, http.StatusOK, false, []string{"status=499"}, []string{"aborted", "cut"}, "4xx"},
		{"a deadline cut after such a statement", []Outcome{statementEnded, DeadlineCut}, false, http.StatusOK, false, cut, nil, "5xx"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			rig := newObservedRig()
			closed, closeClient := context.WithCancel(context.Background())
			closeClient()
			answer := &AnswerObservation{Whole: true}
			func() {
				defer func() {
					if recovered := recover(); (recovered != nil) != row.panics {
						t.Errorf("the handler's panic reached the test as %v", recovered)
					}
				}()
				rig.serve(observedAnswer{httptest.NewRecorder(), answer}, httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(closed), "/r", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(row.status)
					answer.Status = row.status
					for _, step := range row.steps {
						switch step {
						case ClientClosed:
							if marked := MarkClosedByClient(w); marked != row.marked {
								t.Errorf("MarkClosedByClient = %t, want %t", marked, row.marked)
							}
						case statementEnded:
							MarkClientEnded(r.Context())
						default:
							answer.Record(step)
						}
					}
					if row.panics {
						panic(http.ErrAbortHandler)
					}
				})
			}()
			answer.Complete()
			got := line(t, logged)
			carries(t, got, row.want...)
			for _, lacked := range row.lacks {
				if _, carried := members(t, got)[lacked]; carried {
					t.Errorf("access-log line %q carries %s", got, lacked)
				}
			}
			requireObserved(t, rig.registry, http.MethodGet, "/r", row.code, 0)
		})
	}
}

// A 57014 reads as the client's close on a request its client ended, as context.Canceled does,
// whether it is the answer to the server's cancel of the statement (store's request-abort
// handler), the statement's own statement_timeout ending it while that cancel is on its way, or
// a server's wording in another language; on a live request no 57014 does. So does a statement
// on a connection that handler closed (pgconn.ErrConnClosed), and only on a request its client
// ended.
func TestClosedByClientReadsA57014AsTheClientsCloseOnlyOnARequestItsClientEnded(t *testing.T) {
	if MarkedClosedByClient(context.Background()) {
		t.Error("MarkedClosedByClient of a context no request made = true, want false")
	}
	cancelAnswered := fmt.Errorf("read the store: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})
	timedOut := fmt.Errorf("read the store: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"})
	worded := fmt.Errorf("read the store: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "Anweisung wird storniert auf Anfrage des Benutzers"})
	retired := fmt.Errorf("roll the transaction back: %w", pgconn.ErrConnClosed)
	for _, test := range []struct {
		name   string
		live   bool
		err    error
		closed bool
	}{
		{"the request's own cancel", false, fmt.Errorf("read the store: %w", context.Canceled), true},
		{"a dependency's failure", false, errors.New("the store answered 500"), false},
		{"the database's answer to the server's cancel of a request its client ended", false, cancelAnswered, true},
		{"the same answer on a live request", true, cancelAnswered, false},
		{"a statement's own timeout on a live request", true, timedOut, false},
		{"a statement's own timeout on a request its client ended", false, timedOut, true},
		{"a cancel's answer worded in another language on a request its client ended", false, worded, true},
		{"a cancel's answer worded in another language on a live request", true, worded, false},
		{"a statement on the connection the abort closed, on a request its client ended", false, retired, true},
		{"a closed connection on a live request", true, retired, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged, access := &lockedBuffer{}, capture(t)
			logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			request, closeClient := context.WithCancel(context.Background())
			defer closeClient()
			if !test.live {
				closeClient()
			}
			closed, before, after, detached := false, false, false, false
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				before = MarkedClosedByClient(r.Context())
				closed = ClosedByClient(w, test.err)
				w.WriteHeader(http.StatusBadGateway)
				after, detached = MarkedClosedByClient(r.Context()), MarkedClosedByClient(Detached(r.Context()))
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(request))
			want, debug := "status=502", 0
			if test.closed {
				want, debug = "status=499", 1
			}
			if closed != test.closed {
				t.Errorf("ClosedByClient = %v, want %v", closed, test.closed)
			}
			if before || after != test.closed || detached {
				t.Errorf("MarkedClosedByClient before the mark, after it and on a detached context = %v, %v, %v, want false, %v, false",
					before, after, detached, test.closed)
			}
			carries(t, line(t, access), want)
			if got := strings.Count(logged.Lines(closedByClientMessage), "\n"); got != debug {
				t.Errorf("%d debug lines %q, want %d", got, closedByClientMessage, debug)
			}
		})
	}
}

//nolint:paralleltest // it swaps the line's output (capture, SetOutput).
func TestTheReadDeadlineTakesTheCutFieldOfAPastTimeRead(t *testing.T) {
	logged := capture(t)
	answer := &AnswerObservation{Whole: true}
	ended, cancel := context.WithCancelCause(context.Background())
	cancel(ErrReadDeadline)
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		NoteCut(r.Context(), CutFromAsOf)
		w.WriteHeader(http.StatusServiceUnavailable)
		answer.Status = http.StatusServiceUnavailable
		answer.Record(ReadDeadline)
	}), nil).ServeHTTP(observedAnswer{httptest.NewRecorder(), answer}, httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(ended))
	answer.Complete()
	carries(t, line(t, logged), "status=503", "cut=read_deadline")
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestClosedByClientAlsoAnswersForTheReadDeadline(t *testing.T) {
	for _, test := range []struct {
		name    string
		cause   error
		err     error
		ended   bool
		status  string
		debug   int
		skipped bool
	}{
		{"the client's close", nil, fmt.Errorf("read the store: %w", context.Canceled), true, "status=499", 1, true},
		{"the read deadline, as the store's cancel", ErrReadDeadline, fmt.Errorf("read the store: %w", context.Canceled), true, "status=502", 0, true},
		{"the read deadline, as its own cause", ErrReadDeadline, fmt.Errorf("read the store: %w", ErrReadDeadline), true, "status=502", 0, true},
		{"the read deadline, as the database's end of the statement", ErrReadDeadline, &pgconn.PgError{Code: pgerrcode.QueryCanceled}, true, "status=502", 0, true},
		{"the read deadline, as a connection it closed", ErrReadDeadline, fmt.Errorf("read the store: %w", pgconn.ErrConnClosed), true, "status=502", 0, true},
		{"a dependency's failure after the read deadline", ErrReadDeadline, errors.New("the store answered 500"), true, "status=502", 0, false},
		{"a cancel on a live request", nil, fmt.Errorf("read the store: %w", context.Canceled), false, "status=502", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged, access := &lockedBuffer{}, capture(t)
			logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			ctx := context.Background()
			if test.ended {
				ended, cancel := context.WithCancelCause(ctx)
				cancel(test.cause)
				ctx = ended
			}
			skipped := false
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				skipped = ClosedByClient(unwrapping{w}, test.err)
				w.WriteHeader(http.StatusBadGateway)
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(ctx))
			if skipped != test.skipped {
				t.Errorf("ClosedByClient = %v, want %v", skipped, test.skipped)
			}
			carries(t, line(t, access), test.status)
			if got := strings.Count(logged.Lines(closedByClientMessage), "\n"); got != test.debug {
				t.Errorf("%d debug lines %q, want %d", got, closedByClientMessage, test.debug)
			}
		})
	}
}

// The store's request-abort handler marks a request's line closed by its client from pgx's
// context-watcher goroutine once the client has ended the request mid-statement, so the line
// reads 499 even when the statement then ends with its result and the handler writes 200. A
// cancel the handler makes on a live request, a context Detached masks and one that never ends
// mark nothing.
func TestMarkClientEndedMarksOnlyARequestItsClientEnded(t *testing.T) {
	for _, test := range []struct {
		name   string
		live   bool
		cause  error
		of     func(r *http.Request) context.Context
		closed bool
	}{
		{"a statement's context of a request the read deadline ended", false, ErrReadDeadline, func(r *http.Request) context.Context { return r.Context() }, false},
		{"a statement's context of a request its client ended", false, nil, func(r *http.Request) context.Context { return r.Context() }, true},
		{"a handler's own cancel on a live request", true, nil, func(r *http.Request) context.Context {
			ctx, cancel := context.WithCancel(r.Context())
			cancel()
			return ctx
		}, false},
		{"a context Detached masks on a request its client ended", false, nil, func(r *http.Request) context.Context { return Detached(r.Context()) }, false},
		{"a context that never ends, of a request its client ended", false, nil, func(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := capture(t)
			request, end := context.WithCancelCause(context.Background())
			defer end(nil)
			if !test.live {
				end(test.cause)
			}
			marked := false
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.closed {
					go MarkClientEnded(test.of(r))
					testwait.Until(t, "the request's line to be marked by its context watcher", func() (bool, bool) {
						closed := MarkedClosedByClient(r.Context())
						return closed, closed
					})
				} else {
					MarkClientEnded(test.of(r))
				}
				w.WriteHeader(http.StatusOK)
				marked = MarkedClosedByClient(r.Context())
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(request))
			want := "status=200"
			if test.closed {
				want = "status=499"
			}
			if marked != test.closed {
				t.Errorf("MarkedClosedByClient after the mark = %v, want %v", marked, test.closed)
			}
			carries(t, line(t, logged), want)
		})
	}
}

type writerWithoutReadFrom struct {
	header http.Header
	body   bytes.Buffer
}

func (w *writerWithoutReadFrom) Header() http.Header         { return w.header }
func (w *writerWithoutReadFrom) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *writerWithoutReadFrom) WriteHeader(int)             {}

func TestACopiedBodyIsCountedWithoutTheServersReadFrom(t *testing.T) {
	logged := capture(t)
	w := &writerWithoutReadFrom{header: http.Header{}}
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(w, strings.NewReader("twelve bytes"))
	}), nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/r", nil))
	if w.body.String() != "twelve bytes" {
		t.Fatalf("the response body = %q", w.body.String())
	}
	carries(t, line(t, logged), `bytes=12`, `status=200`)
}

func TestASessionKeepsTheCredentialThatNamedIt(t *testing.T) {
	for name, test := range map[string]struct {
		first, firstID string
		session        bool
		want           []string
		absent         string
	}{
		"personal token":    {first: KindToken, firstID: "ada@example.com", session: true, want: []string{`caller_kind=session`, `credential=token:ada@example.com`}},
		"service":           {first: KindService, firstID: "system:serviceaccount:ns:sa", session: true, want: []string{`caller_kind=session`, `credential=service:system:serviceaccount:ns:sa`}},
		"shared token":      {first: KindSharedToken, session: true, want: []string{`caller_kind=session`, `credential=shared-token`}},
		"token, no session": {first: KindToken, firstID: "ada@example.com", want: []string{`caller_kind=token`, `caller=ada@example.com`}, absent: "credential"},
	} {
		t.Run(name, func(t *testing.T) {
			logged := capture(t)
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), test.first, test.firstID)
				if test.session {
					Note(r.Context(), KindSession, "session-0123456789abcdef")
				}
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			got := line(t, logged)
			carries(t, got, test.want...)
			if _, present := members(t, got)[test.absent]; test.absent != "" && present {
				t.Fatalf("access-log line %q carries %q", got, test.absent)
			}
		})
	}
}

func TestTheLineNamesTheAddressAndUserAgentAndKeepsThePathEscaped(t *testing.T) {
	logged := capture(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/agents/a%3Btoken%3Dsecret/messages?q=hidden-query", nil)
	request.Header.Set("X-Forwarded-For", "198.51.100.7, 203.0.113.9")
	request.Header.Set("User-Agent", "dispatch-cli/1.0")
	Handler("/api/v1/agents/{session_id}/messages", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
		ServeHTTP(httptest.NewRecorder(), request)
	got := line(t, logged)
	carries(t, got, `path=/api/v1/agents/a%3Btoken%3Dsecret/messages`, `address=203.0.113.9`, `peer=192.0.2.1`, `user_agent=dispatch-cli/1.0`)
	for _, forbidden := range []string{"hidden-query", "token=secret"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("access-log line %q carries %q", got, forbidden)
		}
	}
}

func TestTheLineNamesTheHostAsWritten(t *testing.T) {
	long := strings.Repeat("h", 4*fieldBytes) + ".example.test"
	for _, row := range []struct{ name, host, want string }{
		{"a mixed-case host", "B.Example.Test", "B.Example.Test"},
		{"a host with a port", "b.example.test:8443", "b.example.test:8443"},
		{"a very long host", long, long[:fieldBytes]},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
			request.Host = row.host
			Handler("/api/v1/whoami", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
				ServeHTTP(httptest.NewRecorder(), request)
			got := line(t, logged)
			carries(t, got, `host=`+row.want)
		})
	}
}

func TestARefusedRequestWritesTheLineWithTheConnectionsAddress(t *testing.T) {
	logged := capture(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil)
	request.Host = "B.Example.Test:8443"
	request.RemoteAddr = "127.0.0.1:40000"
	request.Header.Set("X-Forwarded-For", "198.51.100.8")
	request.Header.Set("User-Agent", "dispatch-cli/1.0")
	response := httptest.NewRecorder()
	Refused(response, request, logform.WordsOf("/api/v1/issues"), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "refused")
	}, nil)
	if response.Code != http.StatusBadRequest || response.Body.String() != "refused" {
		t.Fatalf("the refusal answered %d %q, want the 400 it wrote", response.Code, response.Body.String())
	}
	got := line(t, logged)
	carries(t, got, `method=POST`, `route=`+RefusedRoute, `path=/api/v1/issues`, `caller_kind=anonymous`, `host=B.Example.Test:8443`,
		`address=127.0.0.1`, `peer=127.0.0.1`, `user_agent=dispatch-cli/1.0`, `status=400`, `bytes=7`)
	if strings.Contains(got, "198.51.100.8") {
		t.Fatalf("a refused request's line %q names the address its X-Forwarded-For wrote", got)
	}
}

func TestASearchsLineNamesTheKeyAndShapeItNoted(t *testing.T) {
	logged := capture(t)
	Handler("/api/v1/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		NoteSearch(r.Context(), "0123456789abcdef", "meaning-every")
		NoteSearch(r.Context(), "0123456789abcdef", "meaning-every+broadened")
		NoteSearch(Detached(r.Context()), "fedcba9876543210", "keyword")
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/search?q=hidden-query", nil))
	got := line(t, logged)
	carries(t, got, `search_key=0123456789abcdef`, `search_shape=meaning-every+broadened`)
	for _, forbidden := range []string{"fedcba9876543210", "keyword", "hidden-query"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("access-log line %q carries %q", got, forbidden)
		}
	}
}

func TestARequestThatNotesNoSearchCarriesNoSearchField(t *testing.T) {
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	if got := line(t, logged); strings.Contains(got, "search_") {
		t.Fatalf("access-log line %q carries a search field", got)
	}
}

func TestASearchsLineNamesItsDegradedReasonAndCause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		reason, cause string
		want          []string
	}{
		{"embedder_unavailable", "slots_busy", []string{"search_fallback=keyword", "search_degraded=embedder_unavailable", "search_embedder_unavailable=slots_busy"}},
		{"embedder_unavailable", "embed_failed", []string{"search_fallback=keyword", "search_degraded=embedder_unavailable", "search_embedder_unavailable=embed_failed"}},
		{"meaning_timeout", "", []string{"search_fallback=keyword", "search_degraded=meaning_timeout"}},
		{"indexes_building", "", []string{"search_fallback=keyword", "search_degraded=indexes_building"}},
		{"meaning_partial", "graph_missing", []string{"search_fallback=keyword", "search_degraded=meaning_partial", "search_meaning_partial=graph_missing"}},
		{"meaning_partial", "graph_cold", []string{"search_fallback=keyword", "search_degraded=meaning_partial", "search_meaning_partial=graph_cold"}},
		{"meaning_partial", "reach_failed", []string{"search_fallback=keyword", "search_degraded=meaning_partial", "search_meaning_partial=reach_failed"}},
		{"meaning_partial", "graph_held", []string{"search_fallback=keyword", "search_degraded=meaning_partial", "search_meaning_partial=graph_held"}},
		{"meaning_partial", "filter_budget", []string{"search_fallback=keyword", "search_degraded=meaning_partial", "search_meaning_partial=filter_budget"}},
		{"", "", []string{"search_fallback=keyword"}},
	} {
		t.Run(row.reason+"/"+row.cause, func(t *testing.T) {
			t.Parallel()
			logged := &lockedBuffer{}
			HandlerFuncOn("/api/v1/search", func(w http.ResponseWriter, r *http.Request) {
				NoteSearch(r.Context(), "0123456789abcdef", "meaning-every")
				NoteSearchFallback(r.Context(), "keyword")
				if row.reason != "" {
					NoteSearchDegraded(r.Context(), "indexes_building", "replaced")
					NoteSearchDegraded(r.Context(), row.reason, row.cause)
				}
				NoteSearchDegraded(Detached(r.Context()), "detached_reason", "detached_cause")
			}, nil, slog.New(logging.NewCloudHandler(logged)), nil).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/search", nil))
			got := line(t, logged)
			carries(t, got, row.want...)
			for _, forbidden := range []string{"detached", "replaced"} {
				if strings.Contains(got, forbidden) {
					t.Errorf("access-log line %q carries %q", got, forbidden)
				}
			}
			switch {
			case row.reason == "":
				for _, field := range []string{`"search_degraded"`, `"search_meaning_partial"`, `"search_embedder_unavailable"`} {
					if strings.Contains(got, field) {
						t.Errorf("access-log line %q of a search that noted no reason carries %q", got, field)
					}
				}
			case row.cause == "":
				if field := `"search_` + row.reason + `"`; strings.Contains(got, field) {
					t.Errorf("access-log line %q of a reason with no cause carries %q", got, field)
				}
			}
		})
	}
}

func TestAnIssueCreatesLineNamesEachSearchStepAndTheMarkOfOneThatDidNotRun(t *testing.T) {
	t.Parallel()
	logOf := func(handler http.HandlerFunc) string {
		t.Helper()
		logged := &lockedBuffer{}
		HandlerFuncOn("/api/v1/issues", handler, nil, slog.New(logging.NewCloudHandler(logged)), nil).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil))
		return line(t, logged)
	}
	gate, check, answer, embedding := 37, 120, 9, 412
	ran := logOf(func(w http.ResponseWriter, r *http.Request) {
		NoteCreateSteps(r.Context(), CreateStep{Step: CreateStepRan, MS: &gate}, CreateStep{Step: CreateStepRefused})
		NoteCreateSteps(r.Context(), CreateStep{Step: CreateStepRan, MS: &gate},
			CreateStep{Step: CreateStepRan, MS: &check, AnswerMS: &answer, EmbedMS: &embedding})
		NoteCreateSteps(Detached(r.Context()), CreateStep{Step: CreateStepExternal}, CreateStep{Step: CreateStepRefused})
	})
	carries(t, ran, "near_copy_step=ran", "near_copy_ms=37", "related_check_step=ran", "related_check_ms=120", "related_answer_ms=9", "related_embed_ms=412")

	unembedded := logOf(func(w http.ResponseWriter, r *http.Request) {
		NoteCreateSteps(r.Context(), CreateStep{Step: CreateStepRan, MS: &gate}, CreateStep{Step: CreateStepRan, MS: &check, AnswerMS: &answer})
	})
	carries(t, unembedded, "near_copy_step=ran", "near_copy_ms=37", "related_check_step=ran", "related_check_ms=120", "related_answer_ms=9")
	if strings.Contains(unembedded, "related_embed_ms") {
		t.Errorf("access-log line %q carries related_embed_ms for a check whose embedding never ran", unembedded)
	}

	unanswered := logOf(func(w http.ResponseWriter, r *http.Request) {
		NoteCreateSteps(r.Context(), CreateStep{Step: CreateStepRan, MS: &gate}, CreateStep{Step: CreateStepRan, MS: &check, EmbedMS: &embedding})
	})
	carries(t, unanswered, "near_copy_step=ran", "near_copy_ms=37", "related_check_step=ran", "related_check_ms=120", "related_embed_ms=412")
	if strings.Contains(unanswered, "related_answer_ms") {
		t.Errorf("access-log line %q carries related_answer_ms for a check that chose no answer", unanswered)
	}

	skipped := logOf(func(w http.ResponseWriter, r *http.Request) {
		NoteCreateSteps(r.Context(), CreateStep{Step: CreateStepExternal}, CreateStep{Step: CreateStepRefused})
	})
	carries(t, skipped, "near_copy_step=external", "related_check_step=refused")
	for _, forbidden := range []string{"near_copy_ms", "related_check_ms", "related_answer_ms", "related_embed_ms"} {
		if strings.Contains(skipped, forbidden) {
			t.Errorf("access-log line %q carries %q for a step that did not run", skipped, forbidden)
		}
	}

	if none := logOf(func(http.ResponseWriter, *http.Request) {}); strings.Contains(none, "near_copy") || strings.Contains(none, "related_check") {
		t.Errorf("access-log line %q carries a create's step that no handler noted", none)
	}
}

func TestALineNamesTheReadShapeItWasGiven(t *testing.T) {
	for _, row := range []struct {
		name   string
		shapes []string
	}{
		{name: "nothing noted"},
		{name: "one shape", shapes: []string{"exclude=artifacts"}},
		{name: "the last of two", shapes: []string{"exclude=artifacts", "exclude=artifacts;include=children"}},
		{name: "a shape holding a space and a quote", shapes: []string{`form "a b"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			Handler("/api/v2/issues/{key}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, shape := range row.shapes {
					NoteReadShape(r.Context(), shape)
				}
				NoteReadShape(Detached(r.Context()), "detached=true")
				Note(r.Context(), KindSharedToken, "")
				Note(r.Context(), KindSession, "session-0123456789abcdef")
				_, _ = w.Write([]byte("hello"))
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/issues/A-1?include=hidden-query", nil))
			got := line(t, logged)
			if read := accesslogtest.Timings(t, got); read != [4]int64{} {
				t.Errorf("a request that waited on nothing wrote db_ms, db_calls, db_wait_ms and roster_wait_ms %v, want all 0", read)
			}
			for _, forbidden := range []string{"detached", "hidden-query"} {
				if strings.Contains(got, forbidden) {
					t.Errorf("access-log line %q carries %q", got, forbidden)
				}
			}
			if len(row.shapes) == 0 {
				if strings.Contains(got, "read_shape") {
					t.Fatalf("access-log line %q of a request nothing was noted on carries read_shape", got)
				}
				carries(t, got, "bytes=5", "db_ms=0", "db_calls=0", "db_wait_ms=0", "roster_wait_ms=0", "horizon_wait_ms=0", "github_calls=0", "credential=shared-token")
				return
			}
			last := row.shapes[len(row.shapes)-1]
			carries(t, got, "bytes=5", "db_ms=0", "db_calls=0", "db_wait_ms=0", "roster_wait_ms=0", "horizon_wait_ms=0", "github_calls=0", "read_shape="+last, "credential=shared-token")
			if strings.Count(got, `"read_shape"`) != 1 {
				t.Errorf("access-log line %q names read_shape other than once", got)
			}
		})
	}
}

func TestALineNamesEachRouteOfItsMembersOnceWithItsCount(t *testing.T) {
	logged := capture(t)
	Handler("/api/v2/reference-reads", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var members sync.WaitGroup
		for range 40 {
			for _, route := range []string{"/api/v2/comments/{id}", "", "/api/v1/comments/{id}", "/api/v2/comments/{id}"} {
				members.Go(func() { NoteMemberRoute(r.Context(), route) })
			}
		}
		members.Wait()
		NoteMemberRoute(Detached(r.Context()), "/api/v1/asks/{id}")
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/reference-reads", nil))
	carries(t, line(t, logged), "member_routes=/api/v1/comments/{id}=40,/api/v2/comments/{id}=80,unmatched=40")
}

func TestTheInboxFieldsAreWrittenOnlyOnAPersonsSuccessfulRequestThatSetThem(t *testing.T) {
	const route = "/api/v1/asks/{id}"
	const build = "/assets/index-inbox.js"
	every := func(ctx context.Context) {
		NoteInboxDismissed(ctx, 0)
		NoteInboxState(ctx, InboxStateUnread)
		NoteInboxPage(ctx, InboxPageFirst)
		NoteInboxGated(ctx, 0)
		NoteInboxQuoted(ctx, 0)
	}
	optional := func(ctx context.Context) {
		NoteDirectSend(ctx, "message-1", "envelope-1")
		NoteSearch(ctx, "0123456789abcdef", "keyword")
		NoteSearchFallback(ctx, "keyword-degraded")
		NoteCut(ctx, CutFromAsOf)
	}
	for _, row := range []struct {
		name           string
		kind           string
		status         int
		note           func(context.Context)
		panics, closed bool
		before         []string
		requestID      bool
		want           string
	}{
		{name: "a person's 200, every field set with zero counts", kind: KindUser, status: http.StatusOK,
			note: func(ctx context.Context) { optional(ctx); every(ctx) },
			before: []string{"roster_wait_ms=0", "message_id=message-1", "envoy_envelope_id=envelope-1",
				"search_key=0123456789abcdef", "search_shape=keyword", "search_fallback=keyword-degraded",
				"cut=as_of", "web_build=" + build},
			requestID: true,
			want:      "inbox_dismissed=0 inbox_state=unread inbox_page=first inbox_gated=0 inbox_quoted=0"},
		{name: "a person's 201, the dismissed count alone", kind: KindUser, status: http.StatusCreated,
			note: func(ctx context.Context) {
				NoteFilePickerUpload(ctx, "artifact-1", 2)
				NoteDirectMessage(ctx, "message-2", true)
				NoteInboxDismissed(ctx, 3)
			},
			before: []string{"roster_wait_ms=0", "web_build=" + build,
				"upload_source=" + contracts.DispatchFilePickerUploadSource, "artifact_id=artifact-1", "artifact_version=2",
				"dispatch_message_id=message-2", "message_source=" + contracts.DispatchLiveViewMessageSource},
			requestID: true,
			want:      "inbox_dismissed=3"},
		{name: "a person's committed write after its client closed", kind: KindUser, status: http.StatusCreated,
			note: func(ctx context.Context) {
				NoteFilePickerUpload(ctx, "artifact-closed", 3)
				NoteDirectMessage(ctx, "message-closed", true)
			},
			closed: true,
			before: []string{"upload_source=" + contracts.DispatchFilePickerUploadSource, "artifact_id=artifact-closed", "artifact_version=3",
				"dispatch_message_id=message-closed", "message_source=" + contracts.DispatchLiveViewMessageSource}},
		{name: "a person's 204, the state and the page alone", kind: KindUser, status: http.StatusNoContent,
			note: func(ctx context.Context) {
				NoteInboxState(ctx, InboxStateInbox)
				NoteInboxPage(ctx, InboxPageNext)
			},
			before: []string{"roster_wait_ms=0"},
			want:   "inbox_state=inbox inbox_page=next"},
		{name: "a person's 200, each setter called twice", kind: KindUser, status: http.StatusOK,
			note: func(ctx context.Context) {
				NoteInboxDismissed(ctx, 4)
				NoteInboxState(ctx, InboxStateInbox)
				NoteInboxPage(ctx, InboxPageFirst)
				NoteInboxGated(ctx, 5)
				NoteInboxQuoted(ctx, 6)
				NoteInboxDismissed(ctx, 2)
				NoteInboxState(ctx, InboxStateDismissed)
				NoteInboxPage(ctx, InboxPageNext)
				NoteInboxGated(ctx, 1)
				NoteInboxQuoted(ctx, 0)
			},
			want: "inbox_dismissed=2 inbox_state=dismissed inbox_page=next inbox_gated=1 inbox_quoted=0"},
		{name: "a person's 200, nothing set", kind: KindUser, status: http.StatusOK, note: func(context.Context) {}},
		{name: "a session's 200", kind: KindSession, status: http.StatusOK, note: every},
		{name: "a personal token's 200", kind: KindToken, status: http.StatusOK, note: every},
		{name: "a broker token's 200", kind: KindBrokerToken, status: http.StatusOK, note: every},
		{name: "a person's 400", kind: KindUser, status: http.StatusBadRequest, note: every},
		{name: "a person's 404", kind: KindUser, status: http.StatusNotFound, note: every},
		{name: "a person's 500", kind: KindUser, status: http.StatusInternalServerError, note: every},
		{name: "a person's handler that panics after it answered 200", kind: KindUser, status: http.StatusOK, note: every, panics: true},
		{name: "a person's request its client closed", kind: KindUser, status: http.StatusOK, note: every, closed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			ctx := context.Background()
			if row.closed {
				closed, closeClient := context.WithCancel(ctx)
				closeClient()
				ctx = closed
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/asks/fixture", nil)
			request.Header.Set(contracts.DispatchTimingHeader, "1")
			request.Header.Set(contracts.DispatchWebBuildHeader, build)
			handler := HandlerFunc(route, func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), row.kind, "fixture")
				row.note(r.Context())
				if row.closed && !MarkClosedByClient(w) {
					t.Error("MarkClosedByClient = false for a request its client closed")
				}
				w.WriteHeader(row.status)
				if row.panics {
					panic(http.ErrAbortHandler)
				}
			}, nil)
			func() {
				defer func() {
					if recovered := recover(); recovered != nil && (!row.panics || recovered != http.ErrAbortHandler) {
						t.Fatalf("unexpected panic: %v", recovered)
					}
				}()
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}()
			got := line(t, logged)
			status := row.status
			if row.closed {
				status = StatusClientClosed
			}
			carries(t, got, fmt.Sprintf("status=%d", status))
			if row.panics {
				carries(t, got, "aborted=true")
			}
			carries(t, got, row.before...)
			if row.requestID && accesslogtest.Field(got, "request_id") == "" {
				t.Errorf("access-log line %q carries no request_id", got)
			}
			wanted := strings.Fields(row.want)
			carries(t, got, wanted...)
			for _, name := range []string{"inbox_dismissed", "inbox_state", "inbox_page", "inbox_gated", "inbox_quoted"} {
				named := slices.ContainsFunc(wanted, func(w string) bool { return strings.HasPrefix(w, name+"=") })
				if present := accesslogtest.Field(got, name) != ""; present != named {
					t.Errorf("access-log line %q carries %s: %t, want %t", got, name, present, named)
				}
			}
		})
	}
}

type timingResponseWriter struct {
	*httptest.ResponseRecorder
	early http.Header
}

func (w *timingResponseWriter) WriteHeader(status int) {
	if status == http.StatusEarlyHints {
		w.early = w.Header().Clone()
		return
	}
	w.ResponseRecorder.WriteHeader(status)
}

func (w *timingResponseWriter) ReadFrom(body io.Reader) (int64, error) {
	return io.Copy(w.ResponseRecorder, body)
}

func TestBrowserTimingIDJoinsOnlyEligiblePersonRequests(t *testing.T) {
	const suppliedID = "6b8adbc8-9422-4055-9250-4d858c646d17"
	const read = "/api/v1/asks/{id}"
	const write = "/api/v1/issues/{key}/comments"
	issued := make(map[string]bool)
	for _, tt := range []struct {
		name, method, route, kind string
		values                    []string
		status                    int
		replayed, want            bool
	}{
		{"read", http.MethodGet, read, KindUser, []string{"1"}, http.StatusOK, false, true},
		{"comment thread read", http.MethodGet, "/api/v1/comments/{id}", KindUser, []string{"1"}, http.StatusOK, false, true},
		{"not modified", http.MethodGet, read, KindUser, []string{"1"}, http.StatusNotModified, false, true},
		{"write", http.MethodPost, write, KindUser, []string{"1"}, http.StatusCreated, false, true},
		{"not modified without opt-in", http.MethodGet, read, KindUser, nil, http.StatusNotModified, false, false},
		{"not modified without a person", http.MethodGet, read, KindAnonymous, []string{"1"}, http.StatusNotModified, false, false},
		{"not modified replay", http.MethodGet, read, KindUser, []string{"1"}, http.StatusNotModified, true, false},
		{"legacy header alone", http.MethodGet, read, KindUser, nil, http.StatusOK, false, false},
		{"raw text", http.MethodGet, read, KindUser, []string{"caller text"}, http.StatusOK, false, false},
		{"wrong value", http.MethodGet, read, KindUser, []string{"01"}, http.StatusOK, false, false},
		{"two values", http.MethodGet, read, KindUser, []string{"1", "1"}, http.StatusOK, false, false},
		{"combined values", http.MethodGet, read, KindUser, []string{"1, 1"}, http.StatusOK, false, false},
		{"unlisted route", http.MethodGet, "/api/v1/inbox", KindUser, []string{"1"}, http.StatusOK, false, false},
		{"wrong method", http.MethodPost, read, KindUser, []string{"1"}, http.StatusOK, false, false},
		{"session caller", http.MethodGet, read, KindSession, []string{"1"}, http.StatusOK, false, false},
		{"anonymous caller", http.MethodGet, read, KindAnonymous, []string{"1"}, http.StatusOK, false, false},
		{"failed read", http.MethodGet, read, KindUser, []string{"1"}, http.StatusNotFound, false, false},
		{"replayed write", http.MethodPost, write, KindUser, []string{"1"}, http.StatusCreated, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(tt.method, "/fixture", nil)
			request.Header.Set(contracts.DispatchTimingIDHeader, suppliedID)
			for _, value := range tt.values {
				request.Header.Add(contracts.DispatchTimingHeader, value)
			}
			response := httptest.NewRecorder()
			HandlerFunc(tt.route, func(w http.ResponseWriter, r *http.Request) {
				if tt.kind != KindAnonymous {
					Note(r.Context(), tt.kind, "fixture")
				}
				if tt.replayed {
					w.Header().Set("Idempotency-Replayed", "?1")
				}
				w.WriteHeader(tt.status)
			}, nil).ServeHTTP(response, request)
			result := response.Result()
			defer result.Body.Close()
			if result.StatusCode != tt.status {
				t.Errorf("response status = %d, want %d", result.StatusCode, tt.status)
			}
			got := line(t, logged)
			if strings.Contains(got, suppliedID) || strings.Contains(got, "caller text") {
				t.Fatalf("request header text reached the log: %s", got)
			}
			ids := result.Header.Values(contracts.DispatchTimingIDHeader)
			if !tt.want {
				if len(ids) != 0 || accesslogtest.Field(got, "request_id") != "" {
					t.Fatalf("nonjoining request returned %q or logged a timing ID: %s", ids, got)
				}
				return
			}
			id := requireBrowserTimingID(t, ids, got)
			if id == suppliedID || issued[id] {
				t.Fatalf("fresh request reused timing ID %q", id)
			}
			issued[id] = true
		})
	}
}

func requireBrowserTimingID(t *testing.T, ids []string, logged string) string {
	t.Helper()
	if len(ids) != 1 {
		t.Fatalf("response timing IDs = %q, want one", ids)
	}
	id, err := uuid.Parse(ids[0])
	if err != nil || id.Version() != 4 || id.String() != ids[0] {
		t.Fatalf("response timing ID %q is not a canonical v4 UUID", ids[0])
	}
	if strings.Count(logged, "request_id") != 1 {
		t.Fatalf("want one timing ID in the request log: %s", logged)
	}
	carries(t, logged, "request_id="+ids[0])
	return ids[0]
}

func TestBrowserTimingIDFollowsTheFinalResponse(t *testing.T) {
	for _, tt := range []struct {
		name      string
		write     func(http.ResponseWriter, context.CancelFunc)
		status    int
		published bool
		joined    bool
	}{
		{"early hints then explicit success", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusCreated)
			w.WriteHeader(http.StatusNoContent)
		}, http.StatusCreated, true, true},
		{"early hints then implicit write", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.WriteHeader(http.StatusEarlyHints)
			_, _ = w.Write([]byte("answer"))
		}, http.StatusOK, true, true},
		{"early hints then failure", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusNotFound)
		}, http.StatusNotFound, false, false},
		{"switching protocols is final", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.WriteHeader(http.StatusSwitchingProtocols)
			w.WriteHeader(http.StatusOK)
		}, http.StatusSwitchingProtocols, false, false},
		{"implicit streamed body", func(w http.ResponseWriter, _ context.CancelFunc) {
			_, _ = w.(io.ReaderFrom).ReadFrom(strings.NewReader("answer"))
		}, http.StatusOK, true, true},
		{"stream copy fails after the headers", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.(io.ReaderFrom).ReadFrom(iotest.ErrReader(io.ErrUnexpectedEOF))
		}, http.StatusOK, true, false},
		{"empty stream does not hide a following failure", func(w http.ResponseWriter, _ context.CancelFunc) {
			_, _ = w.(io.ReaderFrom).ReadFrom(strings.NewReader(""))
			w.WriteHeader(http.StatusNotFound)
		}, http.StatusNotFound, false, false},
		{"implicit flush", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.(http.Flusher).Flush()
		}, http.StatusOK, true, true},
		{"implicit empty answer", func(http.ResponseWriter, context.CancelFunc) {}, http.StatusOK, true, true},
		{"client canceled before the answer", func(w http.ResponseWriter, cancel context.CancelFunc) {
			cancel()
			w.WriteHeader(http.StatusOK)
		}, http.StatusOK, false, false},
		{"client canceled before revalidation", func(w http.ResponseWriter, cancel context.CancelFunc) {
			cancel()
			w.WriteHeader(http.StatusNotModified)
		}, http.StatusNotModified, false, false},
		{"client canceled after the headers", func(w http.ResponseWriter, cancel context.CancelFunc) {
			w.WriteHeader(http.StatusOK)
			cancel()
		}, http.StatusOK, true, false},
		{"handler aborts after the headers", func(w http.ResponseWriter, _ context.CancelFunc) {
			w.WriteHeader(http.StatusOK)
			panic(http.ErrAbortHandler)
		}, http.StatusOK, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logged := capture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/asks/fixture", nil)
			request.Header.Set(contracts.DispatchTimingHeader, "1")
			response := &timingResponseWriter{ResponseRecorder: httptest.NewRecorder()}
			handler := HandlerFunc("/api/v1/asks/{id}", func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), KindUser, "fixture")
				w.Header().Set("Link", "</next>; rel=preload")
				tt.write(w, cancel)
			}, nil)
			aborted := func() (panicked any) {
				defer func() { panicked = recover() }()
				handler.ServeHTTP(response, request)
				return nil
			}()
			if aborted != nil && aborted != http.ErrAbortHandler {
				t.Fatalf("unexpected panic: %v", aborted)
			}
			if response.early != nil && (response.early.Get("Link") == "" || len(response.early.Values(contracts.DispatchTimingIDHeader)) != 0) {
				t.Fatalf("the 103 headers = %v, want Link and no timing ID", response.early)
			}
			result := response.Result()
			defer result.Body.Close()
			if result.StatusCode != tt.status || result.Header.Get("Link") == "" {
				t.Errorf("response = %d %v, want %d with Link", result.StatusCode, result.Header, tt.status)
			}
			got := line(t, logged)
			carries(t, got, fmt.Sprintf("status=%d", tt.status))
			ids := result.Header.Values(contracts.DispatchTimingIDHeader)
			if (tt.published && len(ids) != 1) || (!tt.published && len(ids) != 0) {
				t.Errorf("response timing IDs = %q, want header: %v", ids, tt.published)
			}
			if tt.joined {
				requireBrowserTimingID(t, ids, got)
			} else if accesslogtest.Field(got, "request_id") != "" {
				t.Fatalf("nonjoining request logged a timing ID: %s", got)
			}
		})
	}
}

func TestAnUnknownMethodIsClipped(t *testing.T) {
	logged := capture(t)
	request := httptest.NewRequest(http.MethodGet, "/r", nil)
	request.Method = strings.Repeat("M", 4*fieldBytes)
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
		ServeHTTP(httptest.NewRecorder(), request)
	if got := line(t, logged); strings.Contains(got, strings.Repeat("M", fieldBytes+1)) {
		t.Fatalf("access-log line keeps more than %d bytes of the method", fieldBytes)
	}
}

func TestANamedSessionIsClipped(t *testing.T) {
	logged := capture(t)
	long := strings.Repeat("s", 4*fieldBytes)
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSession, long)
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	got := line(t, logged)
	carries(t, got, `caller=`+strings.Repeat("s", fieldBytes))
	if strings.Contains(got, strings.Repeat("s", fieldBytes+1)) {
		t.Fatalf("access-log line keeps more than %d bytes of the named session", fieldBytes)
	}
}

func TestCallerAnswersWhatTheAuthLayerNoted(t *testing.T) {
	type caller struct{ kind, id string }
	read := func(ctx context.Context) caller {
		kind, id := Caller(ctx)
		return caller{kind, id}
	}
	anonymous := caller{KindAnonymous, ""}
	if got := read(context.Background()); got != anonymous {
		t.Errorf("Caller of a context no request made = %+v, want %+v", got, anonymous)
	}
	logged := capture(t)
	var before, noted, detached caller
	Handler("/api/v1/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before = read(r.Context())
		Note(r.Context(), KindSharedToken, "")
		Note(r.Context(), KindSession, "session-0123456789abcdef")
		Note(Detached(r.Context()), KindUser, "nobody@example.com")
		noted = read(r.Context())
		detached = read(Detached(r.Context()))
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/search", nil))
	if before != anonymous {
		t.Errorf("Caller before the authentication layer noted anyone = %+v, want %+v", before, anonymous)
	}
	if want := (caller{KindSession, "session-0123456789abcdef"}); noted != want {
		t.Errorf("Caller after the layer noted the shared token and then the session it named = %+v, want %+v", noted, want)
	}
	if detached != anonymous {
		t.Errorf("Caller of the request's context Detached masks = %+v, want %+v", detached, anonymous)
	}
	carries(t, line(t, logged), `caller_kind=session`, `caller=session-0123456789abcdef`)
}

func TestAFieldThatACallerWroteIsMaskedBeforeItIsCut(t *testing.T) {
	t.Parallel()
	upToTheMark := strings.Repeat("a", fieldBytes-len(" "+credentialform.Mark)) + " "
	if got, want := ClipShown(upToTheMark+credentialformtest.Planteds(t)[0].Text), upToTheMark+credentialform.Mark; got != want {
		t.Errorf("ClipShown of a credential across the cut = %q, want %q", got, want)
	}
}

func TestTwoCallersWhoseIDsHoldACredentialsFormStayTwo(t *testing.T) {
	for _, id := range []string{"ts" + "key-alice@example.org", "ts" + "key-bob@example.org"} {
		for _, sender := range []struct {
			name   string
			note   func(ctx context.Context)
			proved string
		}{
			{"a broker token", func(ctx context.Context) { NoteBrokerToken(ctx, "ada@example.com", id, id) }, id},
			{"the shared token", func(ctx context.Context) { Note(ctx, KindSharedToken, "") }, ""},
		} {
			var charged, proved, acting string
			logged := capture(t)
			Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				sender.note(r.Context())
				NoteActingSession(r.Context(), id)
				charged, proved, acting = ChargedSession(r.Context()), ProvedSession(r.Context()), ActingSession(r.Context())
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			if charged != id || proved != sender.proved || acting != id {
				t.Errorf("the request of the session %s by %s is charged to %q, proved by %q and acts for %q, want its own id", id, sender.name, charged, proved, acting)
			}
			carries(t, line(t, logged), `caller=`+credentialform.Mark+`@example.org`)
		}
		for name, caller := range map[string]callerFacts{
			"a person": {kind: KindUser, id: id}, "a session": {kind: KindSession, id: id}, "a token": {kind: KindToken, tokenID: id},
			"a session that a token acts for": {kind: KindToken, actingSession: id}, "an address": {},
		} {
			shares := NewShares(metrics.New(), clocktest.New(testMinute))
			kind, charged := caller.charged(id)
			shares.charge(kind, charged, time.Second)
			if callers := shares.minutes[0].callers; callers[chargedCaller{kind, id}] == nil {
				t.Errorf("%s, %s, is charged under the keys %v, want its own id", name, id, slices.Collect(maps.Keys(callers)))
			}
		}
		shares := NewShares(metrics.New(), clocktest.New(testMinute))
		refused := httptest.NewRequest(http.MethodGet, "/r", nil)
		refused.RemoteAddr = id
		Refused(httptest.NewRecorder(), refused, logform.WordsOf(), func(_ http.ResponseWriter, r *http.Request) {
			TimingOf(r.Context()).AddDatabase(time.Second, 1)
		}, shares)
		if callers := shares.minutes[0].callers; callers[chargedCaller{chargeAddress, id}] == nil {
			t.Errorf("a refused request from %s is charged under the keys %v, want its own address", id, slices.Collect(maps.Keys(callers)))
		}
	}
}

func TestAClipEndsAtACharacter(t *testing.T) {
	t.Parallel()
	split := strings.Repeat("a", fieldBytes-1) + "€" + strings.Repeat("b", 300)
	for name, clip := range map[string]func(string) string{"ClipID": ClipID, "ClipShown": ClipShown} {
		if got, want := clip(split), split[:fieldBytes-1]; got != want {
			t.Errorf("%s of a text with a character across byte %d = %q, want its first %d bytes", name, fieldBytes, got, fieldBytes-1)
		}
	}
}

func TestEachFieldThatACallerWritesIsMaskedBeforeItsCut(t *testing.T) {
	sent := acrossTheCut(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Method, request.URL.Path, request.Host, request.RemoteAddr = sent, "/"+sent, sent, sent
	for _, header := range []string{"User-Agent", "X-Forwarded-For", contracts.DispatchWebBuildHeader} {
		request.Header.Set(header, sent)
	}
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSession, sent)
		NoteRefusal(w, sent)
		Member(r, "/member", r.URL.EscapedPath(), http.StatusInternalServerError, 0, 0)
	}), nil).ServeHTTP(httptest.NewRecorder(), request)
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 2 {
		t.Fatalf("want the member's line and the request's, got %d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	both := []string{"caller", "host", "address", "peer", "user_agent"}
	for i, fields := range [][]string{both, append(slices.Clone(both), "method", "web_build", "code")} {
		carries(t, lines[i], "path="+[]string{"/member", "/r"}[i])
		for _, field := range fields {
			carries(t, lines[i], field+"="+ClipShown(sent))
		}
	}
}

func TestACredentialsFormInTheSessionOfAPathIsMasked(t *testing.T) {
	logged := capture(t)
	Handler("/api/v1/agents/{session_id}/messages", http.NotFoundHandler(), nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/agents/ts"+"key-alice/messages", nil))
	carries(t, line(t, logged), "path=/api/v1/agents/"+credentialform.Mark+"/messages")
}

func acrossTheCut(t *testing.T) string {
	return strings.Repeat("a", fieldBytes-len(" "+credentialform.Mark)) + " " + credentialformtest.Planteds(t)[0].Text + " tail"
}

func TestTheLineNamesThePagesBuild(t *testing.T) {
	long := strings.Repeat("b", 4*fieldBytes)
	for _, row := range []struct {
		name, route, target, header string
		want                        []string
		absent                      []string
	}{
		{name: "a request's header", route: "/r", target: "/r", header: "/assets/index-a.js",
			want: []string{`web_build=/assets/index-a.js`}},
		{name: "a socket's parameter", route: LiveSocketRoute, target: "/ws/live?web_build=%2Fassets%2Findex-b.js",
			want: []string{`web_build=/assets/index-b.js`}},
		{name: "the parameter on another route", route: "/r", target: "/r?web_build=%2Fassets%2Findex-b.js",
			absent: []string{`"web_build"`, "index-b"}},
		{name: "the header over the parameter", route: LiveSocketRoute, target: "/ws/live?web_build=other", header: "/assets/index-a.js",
			want: []string{`web_build=/assets/index-a.js`}, absent: []string{"other"}},
		{name: "neither", route: "/r", target: "/r?q=hidden-query", absent: []string{`"web_build"`, "hidden-query"}},
		{name: "a long header", route: "/r", target: "/r", header: long,
			want: []string{`web_build=` + strings.Repeat("b", fieldBytes)}, absent: []string{strings.Repeat("b", fieldBytes+1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(http.MethodGet, row.target, nil)
			if row.header != "" {
				request.Header.Set("Dispatch-Web-Build", row.header)
			}
			Handler(row.route, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).ServeHTTP(httptest.NewRecorder(), request)
			got := line(t, logged)
			carries(t, got, row.want...)
			for _, absent := range row.absent {
				if strings.Contains(got, absent) {
					t.Errorf("access-log line %q carries %q", got, absent)
				}
			}
		})
	}
}

func TestTheLineNamesTheBrowserTheTabAndThePurpose(t *testing.T) {
	const browser, tab = "0b7c9a1e-6f1d-4c55-9a53-1f0f6b2f4c11", "5d0e3b7a-2c84-4f0e-8a67-9e1d4c6b7f22"
	sent := http.Header{
		contracts.DispatchWebBrowserHeader: {browser},
		contracts.DispatchWebTabHeader:     {tab},
		contracts.DispatchWebReadHeader:    {"background"},
	}
	with := func(header, value string) http.Header {
		changed := sent.Clone()
		changed.Set(header, value)
		return changed
	}
	parameters := "?web_browser=" + browser + "&web_tab=" + tab + "&web_read=write"
	for _, row := range []struct {
		name, route, target string
		header              http.Header
		want                []string
		absent              []string
	}{
		{name: "a request's headers", route: "/r", target: "/r", header: sent,
			want: []string{"web_browser=" + browser, "web_tab=" + tab, "web_read=background"}},
		{name: "the live socket's parameters", route: LiveSocketRoute, target: "/ws/live" + parameters,
			want: []string{"web_browser=" + browser, "web_tab=" + tab}, absent: []string{"web_read"}},
		{name: "a document socket's parameters", route: DocumentSocketRoute, target: "/ws/doc/room" + parameters + "&web_build=%2Fassets%2Findex-a.js",
			want: []string{"web_browser=" + browser, "web_tab=" + tab, "web_build=/assets/index-a.js"}, absent: []string{"web_read"}},
		{name: "a header over a parameter", route: LiveSocketRoute, target: "/ws/live?web_browser=other&web_tab=other", header: sent,
			want: []string{"web_browser=" + browser, "web_tab=" + tab}, absent: []string{"other"}},
		{name: "the parameters on another route", route: "/r", target: "/r" + parameters,
			absent: []string{"web_browser", "web_tab", "web_read", "started_at", browser, tab}},
		{name: "an identifier of 64 characters", route: "/r", target: "/r", header: with(contracts.DispatchWebTabHeader, strings.Repeat("a", 64)),
			want: []string{"web_tab=" + strings.Repeat("a", 64)}},
		{name: "a longer identifier", route: "/r", target: "/r", header: with(contracts.DispatchWebTabHeader, strings.Repeat("a", 65)),
			want: []string{"web_browser=" + browser}, absent: []string{"web_tab", "aaaa"}},
		{name: "an identifier with another character", route: "/r", target: "/r", header: with(contracts.DispatchWebBrowserHeader, "a\" web_read=write"),
			want: []string{"web_tab=" + tab}, absent: []string{"web_browser", "web_read=write"}},
		{name: "a purpose that is none of the four", route: "/r", target: "/r", header: with(contracts.DispatchWebReadHeader, "urgent"),
			want: []string{"web_tab=" + tab}, absent: []string{"web_read", "urgent"}},
		{name: "a request that names no page", route: "/r", target: "/r",
			absent: []string{"web_browser", "web_tab", "web_read", "started_at"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(http.MethodGet, row.target, nil)
			if row.header != nil {
				request.Header = row.header
			}
			before := time.Now().Truncate(time.Millisecond)
			var inside time.Time
			Handler(row.route, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { inside = time.Now() }), nil).
				ServeHTTP(httptest.NewRecorder(), request)
			got := line(t, logged)
			carries(t, got, row.want...)
			for _, absent := range row.absent {
				if strings.Contains(got, absent) {
					t.Errorf("access-log line %q carries %q", got, absent)
				}
			}
			stamp, named := valueOf(got, "started_at")
			if named != (len(row.want) > 0) {
				t.Fatalf("access-log line %q: started_at named = %t, want it on a page's line alone", got, named)
			}
			if !named {
				return
			}
			if at, err := time.Parse(time.RFC3339, stamp); err != nil || !strings.HasSuffix(stamp, "Z") || at.Before(before) || at.After(inside) {
				t.Errorf("started_at = %q (%v), want UTC from %s to %s", stamp, err, before.UTC(), inside.UTC())
			}
		})
	}
}

func valueOf(line, key string) (string, bool) {
	for _, member := range accesslogtest.Members(line) {
		if member[0] == key {
			return member[1], true
		}
	}
	return "", false
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestAnIssueListsLineNamesTheParametersItsQueryUsesAndNoTextOfTheCaller(t *testing.T) {
	const v1List, v2List, projectList = "/api/v1/issues", "/api/v2/issues", "/api/v2/projects/{key}/issues"
	every := url.Values{}
	for _, key := range issueListQueryKeys {
		every.Add(key, "text-value")
	}
	for _, row := range []struct {
		name, route, target, want string
		method                    string
	}{
		{name: "repeated, escaped and bare names", route: v1List, want: "label,open,project,status",
			target: "/api/v1/issues?status=text-one&project=text-two&status=text-three&%6Cabel=text-four&open"},
		{name: "no query", route: v1List, target: "/api/v1/issues"},
		{name: "an empty query", route: v1List, target: "/api/v1/issues?"},
		{name: "every name the lists take", route: v2List, want: strings.Join(issueListQueryKeys, ","), target: "/api/v2/issues?" + every.Encode()},
		{name: "a title search with an unencoded &", route: v2List, want: "q,status", target: "/api/v2/issues?q=text-one&text-two&status=todo"},
		{name: "a project's title search with an unencoded &", route: projectList, want: "q", target: "/api/v2/projects/P01/issues?q=text-one&text-two=text-three"},
		{name: "names no list takes", route: v1List, target: "/api/v1/issues?text-one&text-two=1"},
		{name: "a create on the list's path", route: v1List, method: http.MethodPost, target: "/api/v1/issues?project=text-one"},
		{name: "a search with an unencoded &", route: "/api/v1/search", target: "/api/v1/search?q=text-one&text-two&project=P01"},
		{name: "a bare search text", route: "/api/v1/search", target: "/api/v1/search?text-one"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			Handler(row.route, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(cmp.Or(row.method, http.MethodGet), row.target, nil))
			got := line(t, logged)
			keys, carried := valueOf(got, "query_keys")
			if carried != (row.want != "") || keys != row.want {
				t.Errorf("access-log line %q names query_keys %q (carried %v), want %q", got, keys, carried, row.want)
			}
			if strings.Contains(got, "text-") {
				t.Errorf("access-log line %q carries text of its query", got)
			}
			accesslogtest.Timings(t, got)
		})
	}
}

// A list's line names the keys that the decoder noted, and not the query's own text. The line of an
// issue list's page that is read by a row's place names page_token and no page of a continued list.
//
//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestAListsLineNamesTheKeysThatItsDecoderNoted(t *testing.T) {
	for _, row := range []struct {
		name, route, target string
		note                func(context.Context)
		keys, page          string
	}{
		{name: "a list", route: "/api/v2/members", target: "/api/v2/members?limit=1&text-one=text-two",
			note: func(ctx context.Context) { NoteListQuery(ctx, []string{"limit", "offset"}) }, keys: "limit,offset"},
		{name: "a list asked for nothing", route: "/api/v2/members", target: "/api/v2/members?text-one",
			note: func(ctx context.Context) { NoteListQuery(ctx, nil) }},
		{name: "an issue list's page by place", route: "/api/v2/issues", target: "/api/v2/issues?page_token=text-one",
			note: NotePlacePage, keys: "page_token"},
		{name: "a later page of a kept list", route: "/api/v2/issues", target: "/api/v2/issues?page_token=text-one",
			note: func(context.Context) {}, keys: "page_token", page: ContinuationLater},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			Handler(row.route, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { row.note(r.Context()) }), nil).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, row.target, nil))
			got := line(t, logged)
			keys, _ := valueOf(got, "query_keys")
			page, _ := valueOf(got, "continuation")
			if keys != row.keys || page != row.page || strings.Contains(got, "text-") {
				t.Errorf("access-log line %q names query_keys %q and continuation %q, want %q and %q, and no text of its query", got, keys, page, row.keys, row.page)
			}
		})
	}
}

// The two issue lists of /api/v2 name the page of a continued list on their line:
// continuation=later on a request whose query holds page_token, whatever else it holds, an empty
// one or one beside continuation=true among them, and continuation=first on one whose query holds
// no page_token and continuation=true. The field comes after every field the line carried before
// it, on a request its handler answered and on one it refused alike, since the recorder reads the
// query itself, as it reads query_keys. A query with continuation=false, or with neither key,
// carries no field; so does a request to another route whose query holds either key; and no line
// names the value of page_token.
func TestTheRecorderWritesTheContinuationPage(t *testing.T) {
	const token = "AWJ1c3QtYS10b2tlbi12YWx1ZS10aGF0LWxlYWtz"
	for _, row := range []struct {
		name, route, target string
		status              int
		want                string
	}{
		{name: "a first page", route: "/api/v2/issues", target: "/api/v2/issues?continuation=true&limit=2",
			status: http.StatusOK, want: ContinuationFirst},
		{name: "a first page of one project's list", route: "/api/v2/projects/{key}/issues",
			target: "/api/v2/projects/P/issues?limit=2&continuation=true", status: http.StatusOK, want: ContinuationFirst},
		{name: "a first page refused for its offset", route: "/api/v2/issues", target: "/api/v2/issues?continuation=true&offset=5",
			status: http.StatusBadRequest, want: ContinuationFirst},
		{name: "a later page", route: "/api/v2/issues", target: "/api/v2/issues?limit=2&page_token=" + token,
			status: http.StatusOK, want: ContinuationLater},
		{name: "a later page of one project's list beside continuation=true", route: "/api/v2/projects/{key}/issues",
			target: "/api/v2/projects/P/issues?continuation=true&page_token=" + token, status: http.StatusOK, want: ContinuationLater},
		{name: "a later page the decoder refused", route: "/api/v2/issues", target: "/api/v2/issues?offset=x&page_token=" + token,
			status: http.StatusBadRequest, want: ContinuationLater},
		{name: "a later page whose list expired", route: "/api/v2/projects/{key}/issues",
			target: "/api/v2/projects/P/issues?page_token=" + token, status: http.StatusGone, want: ContinuationLater},
		{name: "an empty page_token", route: "/api/v2/issues", target: "/api/v2/issues?page_token=",
			status: http.StatusBadRequest, want: ContinuationLater},
		{name: "continuation=false beside an offset", route: "/api/v2/issues", target: "/api/v2/issues?continuation=false&offset=250",
			status: http.StatusOK},
		{name: "neither key", route: "/api/v2/projects/{key}/issues", target: "/api/v2/projects/P/issues?limit=2",
			status: http.StatusOK},
		{name: "no query", route: "/api/v2/issues", target: "/api/v2/issues", status: http.StatusOK},
		{name: "another route's page_token", route: "/api/v1/issues", target: "/api/v1/issues?page_token=" + token,
			status: http.StatusBadRequest},
		{name: "another route's continuation=true", route: "/api/v2/asks", target: "/api/v2/asks?continuation=true",
			status: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			Handler(row.route, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, row.target, nil))
			got := line(t, logged)
			page, carried := valueOf(got, "continuation")
			if carried != (row.want != "") || page != row.want {
				t.Fatalf("access-log line %q names continuation %q (carried %v), want %q (carried %v)", got, page, carried, row.want, row.want != "")
			}
			if read := accesslogtest.Members(got); carried && read[len(read)-1] != [2]string{"continuation", row.want} {
				t.Errorf("access-log line %q does not end with continuation %s, after the fields it carried before", got, row.want)
			}
			carries(t, got, "status="+strconv.Itoa(row.status))
			if strings.Contains(got, token) {
				t.Errorf("access-log line %q carries the value of page_token", got)
			}
			accesslogtest.Timings(t, got)
		})
	}
}

var streamFields = []string{"stream_hold_start_ms", "stream_hold_ms", "stream_fetches", "first_byte_ms", "stream_end"}

var streamStart = time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)

func flush(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() }

func standInStream(fake *clocktest.Fake, rowsAfter bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream := StartStream(r.Context())
		fake.Advance(2 * time.Millisecond)
		stream.Hold()
		fake.Advance(3 * time.Millisecond)
		stream.Fetched()
		fake.Advance(5 * time.Millisecond)
		_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
		flush(w)
		fake.Advance(7 * time.Millisecond)
		stream.Fetched()
		if rowsAfter {
			stream.RowsAfterFirstByte()
			_, _ = io.WriteString(w, `,{"key":"PA-2"}`)
			fake.Advance(4 * time.Millisecond)
			stream.Fetched()
		} else {
			fake.Advance(4 * time.Millisecond)
		}
		_, _ = io.WriteString(w, "]\n")
		fake.Advance(3 * time.Millisecond)
		stream.Release()
		fake.Advance(6 * time.Millisecond)
	}
}

func abortingStream(fake *clocktest.Fake, end func(w http.ResponseWriter, r *http.Request, stream Stream)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream := StartStream(r.Context())
		fake.Advance(2 * time.Millisecond)
		stream.Hold()
		defer stream.Release()
		stream.Fetched()
		fake.Advance(8 * time.Millisecond)
		_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
		flush(w)
		fake.Advance(7 * time.Millisecond)
		stream.Fetched()
		stream.RowsAfterFirstByte()
		end(w, r, stream)
		fake.Advance(3 * time.Millisecond)
		panic(http.ErrAbortHandler)
	}
}

func serveStream(t *testing.T, logged *lockedBuffer, fake *clocktest.Fake, method, target string, handler func(cancel func()) http.HandlerFunc) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	request := httptest.NewRequest(cmp.Or(method, http.MethodGet), target, nil).WithContext(ctx)
	func() {
		defer func() {
			if recovered := recover(); recovered != nil && recovered != http.ErrAbortHandler {
				t.Fatalf("the stand-in stream panicked with %v, want http.ErrAbortHandler", recovered)
			}
		}()
		HandlerFuncOn("/api/v1/issues", handler(cancel), fake, nil, nil).ServeHTTP(httptest.NewRecorder(), request)
	}()
	return line(t, logged)
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestAStreamedAnswersLineHoldsItsFirstByteAndItsHold(t *testing.T) {
	for _, row := range []struct {
		name    string
		method  string
		handler func(fake *clocktest.Fake, cancel func()) http.HandlerFunc
		want    map[string]string
		present []string
		absent  []string
	}{
		{name: "a fetch after the first byte returned a row (B+1 rows or more)",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc { return standInStream(fake, true) },
			want: map[string]string{"status": "200", "elapsed_ms": "30", "stream_hold_start_ms": "2", "stream_hold_ms": "22",
				"stream_fetches": "3", "first_byte_ms": "10"},
			absent: []string{"stream_end", "aborted"}},
		{name: "no fetch after the first byte returned a row (B rows, or fewer)",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc { return standInStream(fake, false) },
			want:    map[string]string{"status": "200", "elapsed_ms": "30", "stream_hold_start_ms": "2", "stream_hold_ms": "22", "stream_fetches": "2"},
			absent:  []string{"first_byte_ms", "stream_end", "aborted"}},
		{name: "an empty answer",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					fake.Advance(2 * time.Millisecond)
					stream.Hold()
					fake.Advance(3 * time.Millisecond)
					stream.Fetched()
					stream.Release()
					fake.Advance(5 * time.Millisecond)
					_, _ = io.WriteString(w, "[]\n")
				}
			},
			want:   map[string]string{"status": "200", "elapsed_ms": "10", "stream_hold_start_ms": "2", "stream_hold_ms": "3", "stream_fetches": "1"},
			absent: []string{"first_byte_ms", "stream_end", "aborted"}},
		{name: "the first write waits in the server's buffer until a later flush carries it",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Hold()
					stream.Fetched()
					fake.Advance(10 * time.Millisecond)
					_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
					fake.Advance(7 * time.Millisecond)
					flush(w)
					fake.Advance(4 * time.Millisecond)
					stream.Fetched()
					stream.RowsAfterFirstByte()
					_, _ = io.WriteString(w, `,{"key":"PA-2"}]`+"\n")
					stream.Release()
				}
			},
			want:   map[string]string{"first_byte_ms": "17", "stream_fetches": "2"},
			absent: []string{"stream_end", "aborted"}},
		{name: "the first flush follows the last fetch that returned a row",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Hold()
					stream.Fetched()
					fake.Advance(10 * time.Millisecond)
					_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
					fake.Advance(7 * time.Millisecond)
					stream.Fetched()
					stream.RowsAfterFirstByte()
					_, _ = io.WriteString(w, `,{"key":"PA-2"}`)
					fake.Advance(4 * time.Millisecond)
					flush(w)
					stream.Fetched()
					_, _ = io.WriteString(w, "]\n")
					stream.Release()
				}
			},
			want:   map[string]string{"status": "200", "elapsed_ms": "21", "stream_fetches": "3"},
			absent: []string{"first_byte_ms", "stream_end", "aborted"}},
		{name: "a HEAD request, whose body net/http drops",
			method:  http.MethodHead,
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc { return standInStream(fake, true) },
			want:    map[string]string{"status": "200", "stream_fetches": "3"},
			absent:  []string{"first_byte_ms", "stream_end", "aborted"}},
		{name: "no flush carried the stream's bytes before the answer ended",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Fetched()
					fake.Advance(10 * time.Millisecond)
					_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
					stream.Fetched()
					stream.RowsAfterFirstByte()
					fake.Advance(7 * time.Millisecond)
					_, _ = io.WriteString(w, `,{"key":"PA-2"}]`+"\n")
				}
			},
			want:   map[string]string{"status": "200", "elapsed_ms": "17", "stream_fetches": "2"},
			absent: []string{"first_byte_ms", "stream_end", "aborted"}},
		{name: "an inner layer holds the first write until it flushes",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					held := bufio.NewWriter(w)
					stream.Hold()
					stream.Fetched()
					fake.Advance(10 * time.Millisecond)
					_, _ = held.WriteString(`[{"key":"PA-1"}`)
					fake.Advance(7 * time.Millisecond)
					_ = held.Flush()
					flush(w)
					stream.Fetched()
					stream.RowsAfterFirstByte()
					_, _ = held.WriteString(`,{"key":"PA-2"}]` + "\n")
					fake.Advance(4 * time.Millisecond)
					_ = held.Flush()
					flush(w)
					stream.Release()
				}
			},
			want:   map[string]string{"first_byte_ms": "17", "stream_fetches": "2", "stream_hold_start_ms": "0", "stream_hold_ms": "21"},
			absent: []string{"stream_end", "aborted"}},
		{name: "the stream's bytes never reached the recorder",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Hold()
					defer stream.Release()
					held := bufio.NewWriter(w)
					stream.Fetched()
					_, _ = held.WriteString(`[{"key":"PA-1"}`)
					fake.Advance(7 * time.Millisecond)
					stream.Fetched()
					stream.RowsAfterFirstByte()
					stream.End(StreamEndWrite)
					panic(http.ErrAbortHandler)
				}
			},
			want:    map[string]string{"status": "500", "bytes": "0", "stream_end": "write", "aborted": "true", "stream_fetches": "2"},
			present: []string{"stream_hold_start_ms", "stream_hold_ms"},
			absent:  []string{"first_byte_ms"}},
		{name: "an early end at a fetch",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return abortingStream(fake, func(_ http.ResponseWriter, _ *http.Request, stream Stream) { stream.End(StreamEndDatabase) })
			},
			want: map[string]string{"status": "200", "stream_end": "database", "aborted": "true", "first_byte_ms": "10",
				"stream_hold_start_ms": "2", "stream_hold_ms": "18", "stream_fetches": "2"}},
		{name: "an early end at a write",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return abortingStream(fake, func(_ http.ResponseWriter, _ *http.Request, stream Stream) { stream.End(StreamEndWrite) })
			},
			want: map[string]string{"status": "200", "stream_end": "write", "aborted": "true", "first_byte_ms": "10"}},
		{name: "an early end at the stream's bound",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return abortingStream(fake, func(_ http.ResponseWriter, _ *http.Request, stream Stream) { stream.End(StreamEndTimeout) })
			},
			want: map[string]string{"status": "200", "stream_end": "timeout", "aborted": "true"}},
		{name: "a cancel after the recorded deadline, at a fetch that failed on it",
			handler: func(fake *clocktest.Fake, cancel func()) http.HandlerFunc {
				return abortingStream(fake, func(w http.ResponseWriter, r *http.Request, stream Stream) {
					stream.Deadline(time.Now().Add(-time.Second))
					cancel()
					watcher := make(chan bool, 1)
					go func() {
						ended := ClientEnded(r.Context())
						MarkClientEnded(r.Context())
						watcher <- ended
					}()
					if <-watcher {
						t.Error("the statement watcher took the stream deadline for a client close")
					}
					if MarkClosedByClient(w) || ClosedByClient(w, fmt.Errorf("fetch the next block: %w", context.Canceled)) ||
						ClosedByClient(w, fmt.Errorf("fetch the next block: %w", pgconn.ErrConnClosed)) || MarkedClosedByClient(r.Context()) {
						t.Error("a cancel after the stream's deadline was taken for its client's close")
					}
					stream.End(StreamEndDatabase)
				})
			},
			want: map[string]string{"status": "200", "stream_end": "timeout", "aborted": "true"}},
		{name: "a cancel after the recorded deadline, with no end recorded",
			handler: func(fake *clocktest.Fake, cancel func()) http.HandlerFunc {
				return abortingStream(fake, func(_ http.ResponseWriter, _ *http.Request, stream Stream) {
					stream.Deadline(time.Now().Add(-time.Second))
					cancel()
				})
			},
			want: map[string]string{"status": "200", "stream_end": "timeout", "aborted": "true"}},
		{name: "a cancel before the recorded deadline",
			handler: func(fake *clocktest.Fake, cancel func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Deadline(time.Now().Add(time.Hour))
					stream.Hold()
					defer stream.Release()
					stream.Fetched()
					_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
					fake.Advance(5 * time.Millisecond)
					cancel()
					if !ClientEnded(r.Context()) {
						t.Error("the statement watcher missed a client close before the stream deadline")
					}
					if !ClosedByClient(w, fmt.Errorf("fetch the next block: %w", context.Canceled)) || !MarkedClosedByClient(r.Context()) {
						t.Error("a cancel before the stream's deadline was not taken for its client's close")
					}
				}
			},
			want:    map[string]string{"status": "499", "stream_fetches": "1"},
			present: []string{"stream_hold_start_ms", "stream_hold_ms"},
			absent:  []string{"stream_end", "aborted", "first_byte_ms"}},
		{name: "a cancel before the recorded deadline, the body ended by a panic",
			handler: func(fake *clocktest.Fake, cancel func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Deadline(time.Now().Add(time.Hour))
					stream.Hold()
					defer stream.Release()
					stream.Fetched()
					_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
					fake.Advance(5 * time.Millisecond)
					cancel()
					if !MarkClosedByClient(w) {
						t.Error("a cancel before the stream's deadline was not taken for its client's close")
					}
					panic(http.ErrAbortHandler)
				}
			},
			want:    map[string]string{"status": "499", "stream_fetches": "1"},
			present: []string{"stream_hold_start_ms", "stream_hold_ms"},
			absent:  []string{"stream_end", "aborted", "first_byte_ms"}},
		{name: "an answer that does not stream",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					fake.Advance(5 * time.Millisecond)
					_, _ = io.WriteString(w, "[]\n")
				}
			},
			want:   map[string]string{"status": "200", "bytes": "3"},
			absent: streamFields},
		{name: "a stream noted where no line is",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					for _, stream := range []Stream{StartStream(Detached(r.Context())), StartStream(context.Background())} {
						stream.Deadline(time.Now())
						stream.Hold()
						stream.Fetched()
						stream.RowsAfterFirstByte()
						stream.End(StreamEndDatabase)
						stream.Release()
					}
					_, _ = io.WriteString(w, "[]\n")
				}
			},
			want:   map[string]string{"status": "200"},
			absent: streamFields},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			fake := clocktest.New(streamStart)
			got := serveStream(t, logged, fake, row.method, "/api/v1/issues?project=PA", func(cancel func()) http.HandlerFunc { return row.handler(fake, cancel) })
			accesslogtest.Timings(t, got)
			for key, want := range row.want {
				if value, carried := valueOf(got, key); !carried || value != want {
					t.Errorf("access-log line %q names %s %q (carried %v), want %q", got, key, value, carried, want)
				}
			}
			for _, key := range row.present {
				if _, carried := valueOf(got, key); !carried {
					t.Errorf("access-log line %q does not name %s", got, key)
				}
			}
			for _, key := range row.absent {
				if _, carried := valueOf(got, key); carried || strings.Contains(got, key) {
					t.Errorf("access-log line %q carries %s", got, key)
				}
			}
			keys := memberOrder(t, got)
			timings := slices.Index(keys, "roster_wait_ms")
			for _, key := range streamFields {
				if at := slices.Index(keys, key); at >= 0 && at < timings {
					t.Errorf("access-log line %q names %s before the four timings", got, key)
				}
			}
		})
	}
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestTheRequestLineShapesForTheJudge(t *testing.T) {
	type shape struct {
		name, target string
		handler      func(fake *clocktest.Fake, cancel func()) http.HandlerFunc
		carries      []string
	}
	streamed := func(end func(w http.ResponseWriter, stream Stream, cancel func())) func(*clocktest.Fake, func()) http.HandlerFunc {
		return func(fake *clocktest.Fake, cancel func()) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), KindToken, "person@example.com")
				stream := StartStream(r.Context())
				stream.Deadline(time.Now().Add(2 * time.Minute))
				fake.Advance(3 * time.Millisecond)
				stream.Hold()
				defer stream.Release()
				fake.Advance(31 * time.Millisecond)
				stream.Fetched()
				_, _ = io.WriteString(w, `[{"key":"P01-1"}`)
				flush(w)
				fake.Advance(7 * time.Millisecond)
				stream.Fetched()
				stream.RowsAfterFirstByte()
				_, _ = io.WriteString(w, `,{"key":"P01-2"}`)
				fake.Advance(770 * time.Millisecond)
				if end != nil {
					end(w, stream, cancel)
					return
				}
				stream.Fetched()
				_, _ = io.WriteString(w, "]\n")
				fake.Advance(2 * time.Millisecond)
			}
		}
	}
	aborts := func(cause string) func(http.ResponseWriter, Stream, func()) {
		return func(_ http.ResponseWriter, stream Stream, _ func()) {
			stream.End(cause)
			panic(http.ErrAbortHandler)
		}
	}
	for _, each := range []shape{
		{name: "a streamed answer", target: "/api/v1/issues?project=P01", handler: streamed(nil),
			carries: []string{"status=200", "stream_hold_start_ms=3", "stream_hold_ms=810", "stream_fetches=3", "first_byte_ms=34"}},
		{name: "a stream that ended at a fetch", target: "/api/v1/issues?project=P01", handler: streamed(aborts(StreamEndDatabase)),
			carries: []string{"stream_end=database", "aborted=true"}},
		{name: "a stream that ended at a write", target: "/api/v1/issues?project=P01", handler: streamed(aborts(StreamEndWrite)),
			carries: []string{"stream_end=write", "aborted=true"}},
		{name: "a stream that ended at its bound", target: "/api/v1/issues?project=P01",
			handler: streamed(func(w http.ResponseWriter, stream Stream, cancel func()) {
				stream.Deadline(time.Now().Add(-time.Millisecond))
				cancel()
				if ClosedByClient(w, fmt.Errorf("write the next block: %w", context.Canceled)) {
					t.Error("a cancel after the stream's deadline was taken for its client's close")
				}
				panic(http.ErrAbortHandler)
			}),
			carries: []string{"status=200", "stream_end=timeout", "aborted=true"}},
		{name: "a stream its client closed", target: "/api/v1/issues?project=P01",
			handler: streamed(func(w http.ResponseWriter, _ Stream, cancel func()) {
				cancel()
				if !ClosedByClient(w, fmt.Errorf("fetch the next block: %w", context.Canceled)) {
					t.Error("a cancel before the stream's deadline was not taken for its client's close")
				}
			}),
			carries: []string{"status=499", "stream_hold_ms=808"}},
		{name: "a line with query_keys", target: "/api/v2/issues?changed_after=0&key=P01-1&key=P01-2&ancestor=P01-3",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					Note(r.Context(), KindToken, "person@example.com")
					fake.Advance(12 * time.Millisecond)
					_, _ = io.WriteString(w, `{"items":[],"total":null,"changed_through":0,"changed_complete":true}`+"\n")
				}
			},
			carries: []string{"status=200", "query_keys=ancestor,changed_after,key"}},
	} {
		t.Run(each.name, func(t *testing.T) {
			logged := capture(t)
			fake := clocktest.New(streamStart)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			request := httptest.NewRequest(http.MethodGet, each.target, nil).WithContext(ctx)
			request.Host = "<name>.<tailnet>.ts.net"
			request.Header.Set("User-Agent", "dispatch-cli/1.0")
			route, _, _ := strings.Cut(each.target, "?")
			func() {
				defer func() {
					if recovered := recover(); recovered != nil && recovered != http.ErrAbortHandler {
						t.Fatalf("the stand-in panicked with %v, want http.ErrAbortHandler", recovered)
					}
				}()
				HandlerFuncOn(route, each.handler(fake, cancel), fake, nil, nil).ServeHTTP(httptest.NewRecorder(), request)
			}()
			got := line(t, logged)
			accesslogtest.Timings(t, got)
			carries(t, got, each.carries...)
			fmt.Println(got)
		})
	}
}

type flushFailing struct {
	*httptest.ResponseRecorder
	failing bool
	err     error
	flushes int
}

func (w *flushFailing) FlushError() error {
	w.flushes++
	if w.failing {
		return w.err
	}
	return nil
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestAFailedLastFlushIsAnEarlyEndAndAClientsCloseIs499(t *testing.T) {
	large := strings.Repeat("x", BufferBeforeChunkingSize+1)
	for _, row := range []struct {
		name    string
		handler func(fail func(), cancel func()) http.HandlerFunc
		plain   bool
		flushes int
		want    map[string]string
		absent  []string
		aborted bool
	}{
		{name: "an identity answer over the buffer whose last flush fails",
			handler: func(fail func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, large); fail() }
			},
			flushes: 1,
			want:    map[string]string{"status": "200", "aborted": "true"}, absent: []string{"stream_end"}, aborted: true},
		{name: "a streamed answer over the buffer whose last flush fails",
			handler: func(fail func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					stream := StartStream(r.Context())
					stream.Hold()
					stream.Fetched()
					_, _ = io.WriteString(w, large)
					stream.Release()
					fail()
				}
			},
			flushes: 1,
			want:    map[string]string{"status": "200", "aborted": "true", "stream_end": "write", "stream_fetches": "1"}, aborted: true},
		{name: "a last flush that fails after the client closed the request",
			handler: func(fail func(), cancel func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, large); fail(); cancel() }
			},
			flushes: 1,
			want:    map[string]string{"status": "499"}, absent: []string{"aborted", "stream_end"}},
		{name: "a small answer that a layer flushed, whose last flush fails",
			handler: func(fail func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, "[]\n")
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Errorf("the handler's own flush failed: %v", err)
					}
					fail()
				}
			},
			flushes: 2,
			want:    map[string]string{"status": "200", "aborted": "true"}, absent: []string{"stream_end"}, aborted: true},
		{name: "a small answer whose last flush would fail is left to net/http",
			handler: func(fail func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "[]\n"); fail() }
			},
			want: map[string]string{"status": "200", "bytes": "3"}, absent: []string{"aborted", "stream_end"}},
		{name: "an answer of exactly the buffer's size is left to net/http",
			handler: func(fail func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, large[:BufferBeforeChunkingSize])
					fail()
				}
			},
			want: map[string]string{"status": "200", "bytes": "2048"}, absent: []string{"aborted", "stream_end"}},
		{name: "a last flush that succeeds",
			handler: func(_ func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, large) }
			},
			flushes: 1,
			want:    map[string]string{"status": "200", "bytes": "2049"}, absent: []string{"aborted", "stream_end"}},
		{name: "a writer that cannot flush",
			handler: func(_ func(), _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, large) }
			},
			plain: true,
			want:  map[string]string{"status": "200", "bytes": "2049"}, absent: []string{"aborted", "stream_end"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			inner := &flushFailing{ResponseRecorder: httptest.NewRecorder(), err: errors.New("the connection broke")}
			var served http.ResponseWriter = inner
			if row.plain {
				served = &writerWithoutReadFrom{header: http.Header{}}
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil).WithContext(ctx)
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				HandlerFunc("/api/v1/issues", row.handler(func() { inner.failing = true }, cancel), nil).ServeHTTP(served, request)
			}()
			if aborted := recovered == http.ErrAbortHandler; aborted != row.aborted || (recovered != nil && !aborted) {
				t.Errorf("the handler panicked with %v, want http.ErrAbortHandler: %v", recovered, row.aborted)
			}
			if !row.plain && inner.flushes != row.flushes {
				t.Errorf("the writer was asked for %d flushes, want %d", inner.flushes, row.flushes)
			}
			got := line(t, logged)
			for key, want := range row.want {
				if value, carried := valueOf(got, key); !carried || value != want {
					t.Errorf("access-log line %q names %s %q (carried %v), want %q", got, key, value, carried, want)
				}
			}
			for _, key := range row.absent {
				if _, carried := valueOf(got, key); carried {
					t.Errorf("access-log line %q carries %s", got, key)
				}
			}
		})
	}
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestASmallAnswerKeepsItsContentLengthAndALargeOneStaysChunked(t *testing.T) {
	for _, row := range []struct {
		name    string
		size    int
		flushed bool
		chunked bool
	}{
		{name: "a three byte answer", size: 3},
		{name: "an answer of exactly the buffer's size", size: BufferBeforeChunkingSize},
		{name: "an answer one byte over the buffer", size: BufferBeforeChunkingSize + 1, chunked: true},
		{name: "a small answer its handler flushed", size: 3, flushed: true, chunked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			body := strings.Repeat("y", row.size)
			server := httptest.NewServer(HandlerFunc("/api/v1/issues", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
				if row.flushed {
					_ = http.NewResponseController(w).Flush()
				}
			}, nil))
			t.Cleanup(server.Close)
			response, err := http.Get(server.URL + "/api/v1/issues")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			defer func() { _ = response.Body.Close() }()
			read, err := io.ReadAll(response.Body)
			if err != nil || string(read) != body {
				t.Fatalf("the body is %d bytes (%v), want the %d bytes written", len(read), err, len(body))
			}
			chunked := slices.Contains(response.TransferEncoding, "chunked")
			if chunked != row.chunked {
				t.Errorf("chunked = %v (Transfer-Encoding %v), want %v", chunked, response.TransferEncoding, row.chunked)
			}
			if !row.chunked && response.ContentLength != int64(len(body)) {
				t.Errorf("Content-Length = %d, want %d, the length of the body", response.ContentLength, len(body))
			}
			if row.chunked && response.ContentLength != -1 {
				t.Errorf("Content-Length = %d on a chunked answer, want none", response.ContentLength)
			}
			testwait.Until(t, "the request's line", func() (struct{}, bool) { return struct{}{}, len(accesslogtest.Lines(logged.String())) == 1 })
		})
	}
}

//nolint:paralleltest // its rows swap the line's output (capture, SetOutput).
func TestAFlushStartsTheAnswerOnlyWhereTheWriterCanFlush(t *testing.T) {
	for _, row := range []struct {
		name        string
		writer      func() http.ResponseWriter
		unsupported bool
		status      string
	}{
		{name: "a writer that cannot flush", writer: func() http.ResponseWriter { return &writerWithoutReadFrom{header: http.Header{}} },
			unsupported: true, status: "404"},
		{name: "a writer that flushes", writer: func() http.ResponseWriter { return httptest.NewRecorder() }, status: "200"},
		{name: "a layer that unwraps to a writer that flushes", writer: func() http.ResponseWriter { return unwrapping{httptest.NewRecorder()} }, status: "200"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			HandlerFunc("/api/v1/issues", func(w http.ResponseWriter, _ *http.Request) {
				err := http.NewResponseController(w).Flush()
				if unsupported := errors.Is(err, http.ErrNotSupported); unsupported != row.unsupported || (err != nil && !unsupported) {
					t.Errorf("the handler's flush answered %v, want http.ErrNotSupported: %v", err, row.unsupported)
				}
				w.WriteHeader(http.StatusNotFound)
			}, nil).ServeHTTP(row.writer(), httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil))
			got := line(t, logged)
			if status, _ := valueOf(got, "status"); status != row.status {
				t.Errorf("access-log line %q names status %q, want %q", got, status, row.status)
			}
		})
	}
}

func TestTheLineIsOneJSONObjectOfTheCloudHandler(t *testing.T) {
	logged := capture(t)
	before := time.Now()
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	after := time.Now()
	written := logged.String()
	if strings.Count(written, "\n") != 1 || !strings.HasSuffix(written, "}\n") || !json.Valid([]byte(written)) {
		t.Fatalf("the request wrote %q, want one JSON object and its newline", written)
	}
	got := line(t, logged)
	read := members(t, got)
	if read["message"] != Message || read["severity"] != "INFO" {
		t.Errorf("message and severity = %v and %v, want %q and INFO", read["message"], read["severity"], Message)
	}
	for _, slogKey := range []string{"msg", "level"} {
		if _, present := read[slogKey]; present {
			t.Errorf("the line carries slog's own %q: %s", slogKey, got)
		}
	}
	stamp, ok := read["time"].(string)
	if !ok || !strings.HasSuffix(stamp, "Z") {
		t.Fatalf("time = %v, want RFC 3339 text in UTC", read["time"])
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || at.Before(before) || at.After(after) {
		t.Errorf("time = %q (%v), want a moment of the request, between %s and %s", stamp, err, before.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano))
	}
}

func TestEveryFieldOfTheLineIsAMember(t *testing.T) {
	const number, text, truth = "number", "text", "true"
	type member struct{ key, kind string }
	every := []member{
		{"method", text}, {"route", text}, {"path", text}, {"caller_kind", text}, {"caller", text},
		{"host", text}, {"address", text}, {"peer", text}, {"user_agent", text},
		{"status", number}, {"elapsed_ms", number}, {"bytes", number}, {"db_ms", number},
		{"db_calls", number}, {"db_wait_ms", number}, {"roster_wait_ms", number}, {"horizon_wait_ms", number}, {"github_calls", number},
		{"commit", text},
	}
	aborted := append(slices.Clip(every),
		member{"db_first_wait_ms", number}, member{"db_later_wait_ms", number}, member{"db_wait_after_commit_ms", number},
		member{"access_check_ms", number}, member{"access_check_ns", number},
		member{"read_shape", text}, member{"member_routes", text}, member{"credential", text}, member{"message_id", text}, member{"envoy_envelope_id", text},
		member{"envoy_stored_at", text}, member{"plugin_receipt_to_accept_ms", number},
		member{"search_key", text}, member{"search_shape", text}, member{"search_fallback", text},
		member{"search_degraded", text}, member{"search_embedder_unavailable", text},
		member{"near_copy_step", text}, member{"near_copy_ms", number},
		member{"related_check_step", text}, member{"related_check_ms", number},
		member{"related_answer_ms", number}, member{"related_embed_ms", number},
		member{"ci_heads_whole", number}, member{"ci_heads_not_whole", number},
		member{"ci_heads_unknown", number}, member{"ci_heads_failed", number},
		member{"cut", text}, member{"web_build", text}, member{"web_browser", text}, member{"web_tab", text},
		member{"web_read", text}, member{"started_at", text}, member{"log_id", text},
		member{"code", text}, member{"aborted", truth},
	)
	answered := append(slices.Clip(every),
		member{"request_id", text}, member{"upload_source", text}, member{"artifact_id", text},
		member{"artifact_version", number}, member{"dispatch_message_id", text}, member{"message_source", text},
		member{"inbox_dismissed", number}, member{"inbox_state", text}, member{"inbox_page", text},
		member{"inbox_gated", number}, member{"inbox_quoted", number},
	)
	streamed := append(slices.Clip(every),
		member{"query_keys", text}, member{"advances_form", text},
		member{"stream_hold_start_ms", number}, member{"stream_hold_ms", number}, member{"stream_fetches", number},
		member{"first_byte_ms", number}, member{"stream_end", text}, member{"aborted", truth},
	)
	edited := append(slices.Clip(every),
		member{"edit_queue_wait_ms", number}, member{"edit_lock_wait_ms", number}, member{"edit_lock_held_ms", number},
		member{"edit_load_ms", number}, member{"edit_servers_wait_ms", number},
		member{"edit_document_open", truth}, member{"edit_history_bytes", number},
		member{"edit_operations", number}, member{"edit_document_bytes", number},
		member{"edit_again_under_lock", text}, member{"edit_runs", number}, member{"edit_loaded_twice", truth},
	)
	continued := append(slices.Clip(every), member{"query_keys", text}, member{"continuation", text})
	tried := append(slices.Clip(every), member{"dry_run", truth}, member{"embed_ms", number}, member{"search_ms", number}, member{"model_ms", number})
	memberOf := append(slices.Clip(every[:12]), member{"commit", text}, member{"member_of", text}, member{"credential", text})
	check := func(t *testing.T, got string, rows []member) {
		t.Helper()
		read := members(t, got)
		order := []string{"time", "severity", "message"}
		for _, row := range rows {
			order = append(order, row.key)
			value, present := read[row.key]
			if !present {
				t.Errorf("the line has no member %q: %s", row.key, got)
				continue
			}
			switch row.kind {
			case number:
				if _, isNumber := value.(float64); !isNumber {
					t.Errorf("member %q = %#v, want a number", row.key, value)
				}
			case truth:
				if value != true {
					t.Errorf("member %q = %#v, want true", row.key, value)
				}
			default:
				if _, isText := value.(string); !isText {
					t.Errorf("member %q = %#v, want text", row.key, value)
				}
			}
		}
		if keys := memberOrder(t, got); strings.Join(keys, ",") != strings.Join(order, ",") {
			t.Errorf("the line's members are %v, want %v: %s", keys, order, got)
		}
	}
	t.Run("a request that notes nothing", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		check(t, line(t, logged), every)
	})
	t.Run("an aborted request that notes everything it can", func(t *testing.T) {
		logged := capture(t)
		request := httptest.NewRequest(http.MethodGet, "/r", nil)
		request.Header.Set("Dispatch-Web-Build", "/assets/index-a.js")
		request.Header.Set("Dispatch-Web-Browser", "browser-1")
		request.Header.Set("Dispatch-Web-Tab", "tab-1")
		request.Header.Set("Dispatch-Web-Read", "interactive")
		func() {
			defer func() { _ = recover() }()
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), KindSharedToken, "")
				Note(r.Context(), KindSession, "session-0123456789abcdef")
				NoteDirectSend(r.Context(), "message-1", "envelope-1")
				NoteDeliveryAccept(r.Context(), "message-1", time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), 12.5)
				NoteSearch(r.Context(), "0123456789abcdef", "meaning-every")
				NoteSearchFallback(r.Context(), "keyword")
				NoteSearchDegraded(r.Context(), "embedder_unavailable", "slots_busy")
				gate, check, answer, embedding := 37, 120, 9, 412
				NoteCreateSteps(r.Context(), CreateStep{Step: CreateStepRan, MS: &gate},
					CreateStep{Step: CreateStepRan, MS: &check, AnswerMS: &answer, EmbedMS: &embedding})
				NoteReadShape(r.Context(), "exclude=artifacts")
				NoteMemberRoute(r.Context(), "/api/v1/comments/{id}")
				NoteCIHeads(r.Context(), CIHeads{Whole: 1, NotWhole: 2, Unknown: 3, Failed: 4})
				LogID(r.Context())
				NoteCut(r.Context(), CutFromAsOf)
				TimingOf(r.Context()).AddDatabase(3*time.Millisecond, 2)
				NoteRefusal(w, "NOT_FOUND")
				TimingOf(r.Context()).AddUnconnectedWait(time.Millisecond)
				TimingOf(r.Context()).AddLaterWait(2 * time.Millisecond)
				TimingOf(r.Context()).AddWaitAfterCommit(3 * time.Millisecond)
				TimingOf(r.Context()).AddAccessCheck(4 * time.Millisecond)
				_, _ = w.Write([]byte("partial"))
				panic(http.ErrAbortHandler)
			}), nil).ServeHTTP(httptest.NewRecorder(), request)
		}()
		check(t, line(t, logged), aborted)
	})
	t.Run("a dry run of a new question", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			NoteDryRun(r.Context())
			NoteComparison(r.Context(), []slog.Attr{slog.Int64("embed_ms", 90), slog.Int64("search_ms", 210), slog.Int64("model_ms", 4100)})
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/r", nil))
		check(t, line(t, logged), tried)
	})
	t.Run("a person's created request that notes everything it can", func(t *testing.T) {
		logged := capture(t)
		const route = "/api/v2/agents/{session_id}/comments"
		request := httptest.NewRequest(http.MethodPost, "/api/v2/agents/session-0123456789abcdef/comments", nil)
		request.Header.Set(contracts.DispatchTimingHeader, "1")
		Handler(route, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Note(r.Context(), KindUser, "alice")
			NoteFilePickerUpload(r.Context(), "artifact-1", 3)
			NoteDirectMessage(r.Context(), "dispatch-message-1", true)
			NoteInboxDismissed(r.Context(), 2)
			NoteInboxState(r.Context(), InboxStateUnread)
			NoteInboxPage(r.Context(), InboxPageFirst)
			NoteInboxGated(r.Context(), 1)
			NoteInboxQuoted(r.Context(), 4)
			w.WriteHeader(http.StatusCreated)
		}), nil).ServeHTTP(httptest.NewRecorder(), request)
		check(t, line(t, logged), answered)
	})
	t.Run("a streamed list that ended early", func(t *testing.T) {
		logged, fake := capture(t), clocktest.New(streamStart)
		got := serveStream(t, logged, fake, "", "/api/v1/issues?project=PA", func(func()) http.HandlerFunc {
			return abortingStream(fake, func(_ http.ResponseWriter, r *http.Request, stream Stream) {
				NoteAdvancesForm(r.Context(), 1, false)
				stream.End(StreamEndDatabase)
			})
		})
		check(t, got, streamed)
	})
	t.Run("a document edit that reached every step", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			StartEdit(r.Context())
			edit := StartEdit(r.Context())
			edit.AskOperations(2)
			edit.AwaitTurn()()
			edit.ReadHistory(7)
			edit.AwaitLock()(true)
			edit.FoundDocument(true)
			edit.Load()()
			edit.AskServers()()
			edit.WroteDocument(9)
			edit.WorkedAgain(EditReplacedHistory)
			edit.LoadsUnderLock()
			edit.LoadsUnderLock()
			edit.ReleaseLock()
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/r", nil))
		check(t, line(t, logged), edited)
	})
	t.Run("a later page of a continued list", func(t *testing.T) {
		logged := capture(t)
		Handler("/api/v2/issues", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), nil).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/issues?limit=2&page_token=x", nil))
		check(t, line(t, logged), continued)
	})
	t.Run("a member that answered a server fault", func(t *testing.T) {
		logged := capture(t)
		Handler("/api/v1/references", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			Note(r.Context(), KindSharedToken, "")
			Note(r.Context(), KindSession, "session-0123456789abcdef")
			Member(r, "/api/v1/issues/{key}/references", "/api/v1/issues/ACME-1/references", http.StatusInternalServerError, 3*time.Millisecond, 7)
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/references", nil))
		lines := accesslogtest.Lines(logged.String())
		if len(lines) != 2 {
			t.Fatalf("the request and its member wrote %d lines, want 2:\n%s", len(lines), logged.String())
		}
		check(t, lines[0], memberOf)
	})
}

// accesslogtest.Members, which the api tests hold a member to "once" and leave a line's own
// members out by, reads the line in either form alike: the JSON object the line's output takes and
// the text line of a logger a handler is given (HandlerOn) give the same members in the same order,
// past those each form names its own way (time, severity or level, message or msg) and elapsed_ms,
// which two requests need not share. A key written twice is read twice in either form.
func TestMembersReadsEitherFormOfTheLineInOrder(t *testing.T) {
	logged, text := capture(t), &lockedBuffer{}
	noted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindUser, "alice")
		NoteSearch(r.Context(), "0123456789abcdef", "keyword")
		w.WriteHeader(http.StatusTeapot)
	})
	for _, handler := range []http.Handler{
		Handler("/api/v1/issues/{key}", noted, nil),
		HandlerOn("/api/v1/issues/{key}", noted, nil, slog.New(slog.NewTextHandler(text, nil)), nil),
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ACME-1", nil)
		request.Header.Set("User-Agent", "members test/1")
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	want := [][2]string{
		{"method", "GET"}, {"route", "/api/v1/issues/{key}"}, {"path", "/api/v1/issues/ACME-1"},
		{"caller_kind", "user"}, {"caller", "alice"}, {"host", "example.com"}, {"address", "192.0.2.1"},
		{"peer", "192.0.2.1"}, {"user_agent", "members test/1"}, {"status", "418"}, {"bytes", "0"},
		{"db_ms", "0"}, {"db_calls", "0"}, {"db_wait_ms", "0"}, {"roster_wait_ms", "0"}, {"horizon_wait_ms", "0"}, {"github_calls", "0"}, {"commit", ""},
		{"search_key", "0123456789abcdef"}, {"search_shape", "keyword"},
	}
	for form, got := range map[string]string{"JSON": line(t, logged), "text": line(t, text)} {
		read := slices.DeleteFunc(accesslogtest.Members(got), func(member [2]string) bool {
			return slices.Contains([]string{"time", "severity", "level", "message", "msg", "elapsed_ms"}, member[0])
		})
		if !slices.Equal(read, want) {
			t.Errorf("the %s line %q reads as %q, want %q", form, got, read, want)
		}
	}
	for line, want := range map[string][][2]string{
		`{"a":"1","a":2}`: {{"a", "1"}, {"a", "2"}},
		`a=1 a="2 3"`:     {{"a", "1"}, {"a", "2 3"}},
	} {
		if read := accesslogtest.Members(line); !slices.Equal(read, want) {
			t.Errorf("%q reads as %q, want %q", line, read, want)
		}
	}
}

func TestRouteOfUsesTheRequestsRecorder(t *testing.T) {
	t.Parallel()
	if got := RouteOf(context.Background()); got != "" {
		t.Fatalf("a bare context names route %q", got)
	}
	for _, pattern := range []string{"/api/v1/issues/{key}/comments", "/ws/doc/{room}", "/ws/live"} {
		t.Run(pattern, func(t *testing.T) {
			handler := Handler(pattern, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				for _, ctx := range []context.Context{r.Context(), context.WithoutCancel(r.Context())} {
					if got := RouteOf(ctx); got != pattern {
						t.Errorf("RouteOf = %q, want the registered pattern %q", got, pattern)
					}
				}
				if got := RouteOf(Detached(r.Context())); got != "" {
					t.Errorf("a context with its recorder masked names route %q", got)
				}
			}), nil)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/concrete-path?value=private", nil))
		})
	}
}

func TestEveryRequestLineNamesTheCommitItsProcessServes(t *testing.T) {
	const announcement = "dispatch: every live server process serves one build; announced it"
	const announced = "fedcba9876543210fedcba9876543210fedcba98"
	for _, row := range []struct{ name, commit string }{
		{"a build stamped with its commit", "0123456789abcdef0123456789abcdef01234567"},
		{"a build that carries none", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged, process := capture(t), &lockedBuffer{}
			logtest.SetDefault(t, logging.NewCloudHandler(process))
			mux := http.NewServeMux()
			mux.Handle("GET /answers", Handler("/answers", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), KindSharedToken, "")
				Note(r.Context(), KindSession, "session-0123456789abcdef")
				slog.Info(announcement, "commit", announced, "seq", 1, "processes", 2)
			}), nil))
			mux.Handle("GET /fails", Handler("/fails", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			}), nil))
			mux.Handle("GET /aborts", Handler("/aborts", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				panic(http.ErrAbortHandler)
			}), nil))
			mux.Handle("GET /reads", Handler("/reads", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				Member(r, "/single", "/single", http.StatusServiceUnavailable, time.Millisecond, 7)
			}), nil))
			mux.HandleFunc("POST /refused", func(w http.ResponseWriter, r *http.Request) {
				Refused(w, r, logform.WordsOf(), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }, nil)
			})
			base := WithCommit(context.Background(), row.commit)
			for _, request := range []*http.Request{
				httptest.NewRequest(http.MethodGet, "/answers", nil),
				httptest.NewRequest(http.MethodGet, "/fails", nil),
				httptest.NewRequest(http.MethodGet, "/aborts", nil),
				httptest.NewRequest(http.MethodPost, "/refused", nil),
				httptest.NewRequest(http.MethodGet, "/reads", nil),
			} {
				func() {
					defer func() {
						if recovered := recover(); recovered != nil && recovered != http.ErrAbortHandler {
							panic(recovered)
						}
					}()
					mux.ServeHTTP(httptest.NewRecorder(), request.WithContext(base))
				}()
			}
			lines := accesslogtest.Lines(logged.String())
			if len(lines) != 6 {
				t.Fatalf("want six access-log lines, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			const memberLine = 4
			commits := func(line string) (values, after []string) {
				previous := ""
				for _, member := range accesslogtest.Members(line) {
					if member[0] == "commit" {
						values, after = append(values, member[1]), append(after, previous)
					}
					previous = member[0]
				}
				return values, after
			}
			for i, line := range lines {
				place := "github_calls"
				if i == memberLine {
					place = "bytes"
				}
				if values, after := commits(line); !slices.Equal(values, []string{row.commit}) || !slices.Equal(after, []string{place}) {
					t.Errorf("access-log line %q does not carry commit %q once, right after %s", line, row.commit, place)
				}
			}
			carries(t, lines[0], `status=200`, `credential=shared-token`)
			carries(t, lines[1], `status=500`)
			carries(t, lines[2], `status=500`, `aborted=true`)
			carries(t, lines[3], `route=`+RefusedRoute, `status=400`)
			carries(t, lines[memberLine], `route=/single`, `member_of=/reads`, `status=503`)
			carries(t, lines[5], `route=/reads`, `status=200`)
			var announcements []string
			for written := range strings.Lines(process.String()) {
				if accesslogtest.Field(written, "message") == announcement {
					announcements = append(announcements, written)
				}
			}
			if len(announcements) != 1 {
				t.Fatalf("the process's log holds the announcements %q, want one", announcements)
			}
			if values, _ := commits(announcements[0]); !slices.Equal(values, []string{announced}) {
				t.Fatalf("the announcement written while a request was served reads %q, want its own commit %s alone", announcements[0], announced)
			}
		})
	}
}

func Handler(route string, next http.Handler, shares *Shares) http.Handler {
	return HandlerOn(route, next, nil, nil, shares)
}

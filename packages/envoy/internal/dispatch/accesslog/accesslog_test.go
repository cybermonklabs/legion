package accesslog

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lockedBuffer is a log sink a handler's goroutines may write while the test reads it.
type lockedBuffer = logtest.Buffer

// capture sends the default logger's lines to a buffer for the test's lifetime.
func capture(t *testing.T) *lockedBuffer {
	t.Helper()
	logged := &lockedBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	return logged
}

// line is the one access-log line logged holds.
func line(t *testing.T, logged *lockedBuffer) string {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return lines[0]
}

// accesslogtest, which these tests read the line through, holds its own copy of Message, since
// it cannot import this package: the two are one text.
func TestTheLinesReaderMatchesTheLinesMessage(t *testing.T) {
	if accesslogtest.Message != Message {
		t.Fatalf("accesslogtest.Message = %q, want accesslog.Message %q", accesslogtest.Message, Message)
	}
}

func carries(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("access-log line %q does not carry %q", got, w)
		}
	}
}

// A handler that panics, as an artifact download aborts with http.ErrAbortHandler when its store
// fails mid-stream, still writes its line, marked aborted, and the panic still reaches net/http.
func TestAPanickingHandlerStillWritesItsLine(t *testing.T) {
	logged := capture(t)
	handler := Handler("/api/v1/artifacts/{id}/files", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindUser, "alice")
		_, _ = w.Write([]byte("partial"))
		panic(http.ErrAbortHandler)
	}))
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

// A handler that panics before it writes anything is logged as 500, though the client gets a
// closed connection rather than a status.
func TestAHandlerThatPanicsBeforeWritingIsLoggedAsA500(t *testing.T) {
	logged := capture(t)
	handler := Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	func() {
		defer func() { _ = recover() }()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	}()
	carries(t, line(t, logged), `status=500`, `aborted=true`)
}

// A request that completes carries no aborted field.
func TestACompletedRequestIsNotMarkedAborted(t *testing.T) {
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	if got := line(t, logged); strings.Contains(got, "aborted") {
		t.Fatalf("access-log line %q is marked aborted", got)
	}
}

func TestRequestStartEvidenceAcrossCutoff(t *testing.T) {
	logged := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	clk := clocktest.New(time.Unix(0, 0))
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := HandlerOn("/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/crossing" {
			close(entered)
			<-release
		}
		clk.Advance(37*time.Millisecond + 900*time.Microsecond)
		w.WriteHeader(http.StatusNoContent)
	}), clk, logger)
	handler = RecordRequestStart(handler)

	opened := time.Now()
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/crossing", nil))
	}()
	<-entered
	// The text logger's completion time has millisecond precision. Release the request
	// one tick past the cutoff so the actual logged completion is unambiguously after it.
	cutoff := time.Now().Truncate(time.Millisecond).Add(time.Millisecond)
	timer := time.NewTimer(time.Until(cutoff.Add(time.Millisecond)))
	<-timer.C
	close(release)
	<-done
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/after", nil))
	finished := time.Now()

	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 2 {
		t.Fatalf("want two completed requests, got %d:\n%s", len(lines), logged.String())
	}
	field := func(logLine, key string) string {
		for attr := range strings.FieldsSeq(logLine) {
			if value, ok := strings.CutPrefix(attr, key+"="); ok {
				return value
			}
		}
		return ""
	}
	timestamp := func(logLine, key string) time.Time {
		value := field(logLine, key)
		stamp, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t.Errorf("%s: invalid %s timestamp %q: %v", field(logLine, "path"), key, value, err)
		}
		return stamp
	}
	t.Logf("window=[%s, %s)\n%s", opened.UTC().Format(time.RFC3339Nano), cutoff.UTC().Format(time.RFC3339Nano), logged.String())
	for i, path := range []string{"/crossing", "/after"} {
		logLine := lines[i]
		if got := field(logLine, "path"); got != path {
			t.Fatalf("request %d: got path %q, want %q", i, got, path)
		}
		if got := field(logLine, "elapsed_ms"); got != "37" {
			t.Errorf("%s: elapsed_ms = %q, want 37 from the injected clock", path, got)
		}
		if completion := timestamp(logLine, "time"); !completion.After(cutoff) {
			t.Errorf("%s: completion-only probe must put the request after the cutoff, got %s", path, completion)
		}
	}
	for i, path := range []string{"/crossing", "/after"} {
		start := timestamp(lines[i], "request_started_at")
		if start.IsZero() {
			continue
		}
		inWindow := !start.Before(opened) && start.Before(cutoff)
		if start.Before(opened) || start.After(finished) || inWindow != (i == 0) {
			t.Errorf("%s: request start %s gives in-window=%t, want %t within the real clock bounds", path, start, inWindow, i == 0)
		}
	}
}

func TestRequestStartEvidenceRequiresTestHooks(t *testing.T) {
	for _, path := range []struct {
		name   string
		route  string
		status int
		serve  http.Handler
	}{
		{"normal", "/probe", 204, HandlerFunc("/probe", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})},
		{"refused", RefusedRoute, 400, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Refused(w, r, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
			})
		})},
	} {
		t.Run(path.name, func(t *testing.T) {
			for _, gate := range []struct {
				name    string
				enabled bool
			}{{"on", true}, {"off", false}} {
				t.Run(gate.name, func(t *testing.T) {
					logged := capture(t)
					handler := path.serve
					if gate.enabled {
						handler = RecordRequestStart(handler)
					}
					handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/probe", nil))
					got := line(t, logged)
					carries(t, got, " route="+path.route+" ", fmt.Sprintf(" status=%d ", path.status))
					t.Log(got)
					if hasStart := strings.Contains(got, " request_started_at="); hasStart != gate.enabled {
						t.Errorf("request_started_at present = %t, want %t", hasStart, gate.enabled)
					}
				})
			}
		})
	}
}

// A request that waits on nothing writes its four timings and its github_calls as 0: they are on
// every line, right after bytes and before the fields a line may leave out, so status, elapsed_ms
// and bytes stay next to each other.
func TestARequestThatWaitsOnNothingWritesItsTimingsAsZero(t *testing.T) {
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSharedToken, "")
		Note(r.Context(), KindSession, "session-0123456789abcdef")
		_, _ = w.Write([]byte("hello"))
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	got := line(t, logged)
	if read := accesslogtest.Timings(t, got); read != [4]int64{} {
		t.Fatalf("a request that waited on nothing wrote db_ms, db_calls, db_wait_ms and roster_wait_ms %v, want all 0", read)
	}
	carries(t, got, ` bytes=5 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0 github_calls=0 credential=shared-token`)
}

// The line writes what its request's Timing was given, from any goroutine of the request: each sum
// is kept in nanoseconds and cut to milliseconds once, so eight adds of 1.5 ms write 12, where
// eight cuts would write 8. A context that carries no line, the server's own or one Detached masks,
// has no Timing, and an add to that nil Timing reaches no line.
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
			})
		}
		adds.Wait()
		TimingOf(Detached(r.Context())).AddDatabase(time.Second, 1)
		TimingOf(context.Background()).AddRosterWait(time.Second)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	if read, want := accesslogtest.Timings(t, line(t, logged)), [4]int64{12, 16, 10, 6}; read != want {
		t.Fatalf("db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want %v", read, want)
	}
}

// unwrapping is a writer layer that hands its writer on through Unwrap, as api's layers do.
type unwrapping struct{ http.ResponseWriter }

func (u unwrapping) Unwrap() http.ResponseWriter { return u.ResponseWriter }

// hiding is a writer layer that hides what it wraps, as api.keyedAnswer does.
type hiding struct{ http.ResponseWriter }

// A request whose own context its client ended is marked closed through every layer that unwraps
// to the recorder, and its line reads 499 in place of the 500 its handler answered, which the
// client is still sent. A request whose context is live, or ended at a deadline rather than by
// its client, and a writer that hides the recorder, are not marked, and their lines keep the 500.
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
			})).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(test.end(context.Background())))
			if marked != test.marked {
				t.Errorf("MarkClosedByClient = %v, want %v", marked, test.marked)
			}
			want := "status=500 "
			if test.marked {
				want = "status=499 "
			}
			carries(t, line(t, logged), " "+want)
			if response.Code != http.StatusInternalServerError {
				t.Errorf("the client was sent %d, want the 500 the handler wrote", response.Code)
			}
		})
	}
}

// ClosedByClient takes a failure as the client's closing only when the failure is the request's
// own cancel and the client ended the request: its line then reads 499 and one debug line stands
// for it. Any other failure that reaches a request its client also ended - a dependency's answer
// that landed with the close - keeps the status its handler writes, and no debug line.
// MarkedClosedByClient reads that same mark off the request's context, so a reader beside the
// line (a search's record) names the line's status: false before the mark, and after it exactly
// what the line says; false too for a context no request made and one Detached masks.
func TestClosedByClientIsOnlyTheClientsOwnCancel(t *testing.T) {
	if MarkedClosedByClient(context.Background()) {
		t.Error("MarkedClosedByClient of a context no request made = true, want false")
	}
	for _, test := range []struct {
		name   string
		err    error
		closed bool
	}{
		{"the request's own cancel", fmt.Errorf("read the store: %w", context.Canceled), true},
		{"a dependency's failure", errors.New("the store answered 500"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := &lockedBuffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			ended, closeClient := context.WithCancel(context.Background())
			closeClient()
			closed, before, after, detached := false, false, false, false
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				before = MarkedClosedByClient(r.Context())
				closed = ClosedByClient(w, test.err)
				w.WriteHeader(http.StatusBadGateway)
				after, detached = MarkedClosedByClient(r.Context()), MarkedClosedByClient(Detached(r.Context()))
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(ended))
			want, debug := "status=502 ", 0
			if test.closed {
				want, debug = "status=499 ", 1
			}
			if closed != test.closed {
				t.Errorf("ClosedByClient = %v, want %v", closed, test.closed)
			}
			if before || after != test.closed || detached {
				t.Errorf("MarkedClosedByClient before the mark, after it and on a detached context = %v, %v, %v, want false, %v, false",
					before, after, detached, test.closed)
			}
			carries(t, line(t, logged), " "+want)
			if got := strings.Count(logged.Lines(closedByClientMessage), "\n"); got != debug {
				t.Errorf("%d debug lines %q, want %d", got, closedByClientMessage, debug)
			}
		})
	}
}

// writerWithoutReadFrom is a response writer with no ReadFrom of its own.
type writerWithoutReadFrom struct {
	header http.Header
	body   bytes.Buffer
}

func (w *writerWithoutReadFrom) Header() http.Header         { return w.header }
func (w *writerWithoutReadFrom) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *writerWithoutReadFrom) WriteHeader(int)             {}

// A body streamed with io.Copy counts its bytes even when the server's writer has no ReadFrom.
func TestACopiedBodyIsCountedWithoutTheServersReadFrom(t *testing.T) {
	logged := capture(t)
	w := &writerWithoutReadFrom{header: http.Header{}}
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(w, strings.NewReader("twelve bytes"))
	})).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/r", nil))
	if w.body.String() != "twelve bytes" {
		t.Fatalf("the response body = %q", w.body.String())
	}
	carries(t, line(t, logged), `bytes=12`, `status=200`)
}

// A caller resolved on a detached context names no one, so a heartbeat that resolves only the
// bearer's credential leaves the session the request named on the line.
func TestADetachedResolutionLeavesTheLinesCaller(t *testing.T) {
	logged := capture(t)
	Handler("/ws/doc/{room}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSharedToken, "")
		Note(r.Context(), KindSession, "session-0123456789abcdef")
		Note(Detached(r.Context()), KindSharedToken, "")
		Note(Detached(context.Background()), KindUser, "nobody")
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ws/doc/x", nil))
	carries(t, line(t, logged), `caller_kind=session`, `caller=session-0123456789abcdef`)
}

// A session named after a bearer credential keeps that credential on the line, since the session
// id is text the caller wrote; a request naming no session carries no credential field.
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
		"token, no session": {first: KindToken, firstID: "ada@example.com", want: []string{`caller_kind=token`, `caller=ada@example.com`}, absent: "credential="},
	} {
		t.Run(name, func(t *testing.T) {
			logged := capture(t)
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), test.first, test.firstID)
				if test.session {
					Note(r.Context(), KindSession, "session-0123456789abcdef")
				}
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			got := line(t, logged)
			carries(t, got, test.want...)
			if test.absent != "" && strings.Contains(got, test.absent) {
				t.Fatalf("access-log line %q carries %q", got, test.absent)
			}
		})
	}
}

// The line names the address the load balancer saw and the user agent, so callers sharing one
// credential can still be told apart; it keeps the path escaped and never its query string.
func TestTheLineNamesTheAddressAndUserAgentAndKeepsThePathEscaped(t *testing.T) {
	logged := capture(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/a%2Fb%3Ftoken%3Dsecret?q=hidden-query", nil)
	request.Header.Set("X-Forwarded-For", "198.51.100.7, 203.0.113.9")
	request.Header.Set("User-Agent", "dispatch-cli/1.0")
	Handler("/api/v1/issues/{key}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), request)
	got := line(t, logged)
	carries(t, got, `path=/api/v1/issues/a%2Fb%3Ftoken%3Dsecret `, `address=203.0.113.9`, `peer=192.0.2.1 `, `user_agent=dispatch-cli/1.0`)
	for _, forbidden := range []string{"hidden-query", "token=secret"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("access-log line %q carries %q", got, forbidden)
		}
	}
}

// The line names the Host the request was sent to as the client wrote it, its case and its port
// kept, so an operator reads which of the server's addresses each caller uses, and a Host is the
// caller's own text, so the line keeps at most fieldBytes of it.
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
			Handler("/api/v1/whoami", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
				ServeHTTP(httptest.NewRecorder(), request)
			got := line(t, logged)
			carries(t, got, ` host=`+row.want+` `)
		})
	}
}

// A request refused before any route read it writes the line every request writes, under the
// route RefusedRoute, with what its refusal answered, and with the connection's own address: the
// X-Forwarded-For that would name another is the header the refusal is about.
func TestARefusedRequestWritesTheLineWithTheConnectionsAddress(t *testing.T) {
	logged := capture(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil)
	request.Host = "B.Example.Test:8443"
	request.RemoteAddr = "127.0.0.1:40000"
	request.Header.Set("X-Forwarded-For", "198.51.100.8")
	request.Header.Set("User-Agent", "dispatch-cli/1.0")
	response := httptest.NewRecorder()
	Refused(response, request, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "refused")
	})
	if response.Code != http.StatusBadRequest || response.Body.String() != "refused" {
		t.Fatalf("the refusal answered %d %q, want the 400 it wrote", response.Code, response.Body.String())
	}
	got := line(t, logged)
	carries(t, got, `method=POST`, `route=`+RefusedRoute+` `, `path=/api/v1/issues `, `caller_kind=anonymous`, `host=B.Example.Test:8443 `,
		`address=127.0.0.1 `, `peer=127.0.0.1 `, `user_agent=dispatch-cli/1.0`, `status=400`, `bytes=7`)
	if strings.Contains(got, "198.51.100.8") {
		t.Fatalf("a refused request's line %q names the address its X-Forwarded-For wrote", got)
	}
}

// A search's line names the keyed hash and the shape it noted, the last noting winning, as a
// broadened second run replaces the first run's shape; a search noted on a detached context names
// nothing on the line.
func TestASearchsLineNamesTheKeyAndShapeItNoted(t *testing.T) {
	logged := capture(t)
	Handler("/api/v1/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		NoteSearch(r.Context(), "0123456789abcdef", "meaning-every")
		NoteSearch(r.Context(), "0123456789abcdef", "meaning-every+broadened")
		NoteSearch(Detached(r.Context()), "fedcba9876543210", "keyword")
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/search?q=hidden-query", nil))
	got := line(t, logged)
	carries(t, got, ` search_key=0123456789abcdef `, ` search_shape=meaning-every+broadened`)
	for _, forbidden := range []string{"fedcba9876543210", "search_shape=keyword", "hidden-query"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("access-log line %q carries %q", got, forbidden)
		}
	}
}

// A request that notes no search carries neither search field.
func TestARequestThatNotesNoSearchCarriesNoSearchField(t *testing.T) {
	logged := capture(t)
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	if got := line(t, logged); strings.Contains(got, "search_") {
		t.Fatalf("access-log line %q carries a search field", got)
	}
}

// A read's line names the form its route noted (NoteReadShape) as read_shape, the first field
// after the run of status, elapsed_ms, bytes, the four timings and github_calls, so a production
// look still reads that run whole, and before every other field a line may carry. The last noting
// wins, a noting on a detached context names nothing, and a request nothing was noted on carries no
// read_shape. The shape is written as every other field is: the log's text handler quotes one
// that holds `=`, a space or a quote, as it quotes any value that does, and the line holds no part
// of the query it was read from.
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
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/issues/A-1?include=hidden-query", nil))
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
				carries(t, got, ` bytes=5 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0 github_calls=0 credential=shared-token`)
				return
			}
			last := row.shapes[len(row.shapes)-1]
			carries(t, got, ` bytes=5 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0 github_calls=0 read_shape=`+strconv.Quote(last)+` credential=shared-token`)
			if strings.Count(got, "read_shape=") != 1 {
				t.Errorf("access-log line %q names read_shape other than once", got)
			}
		})
	}
}

// The five Inbox fields go on the line of a signed-in person's request that answered 2xx and did
// not abort, each only where a handler set it: inbox_dismissed, inbox_state, inbox_page,
// inbox_gated and inbox_quoted, in that order, after every field the line writes today (the
// timings, the optional fields its request carries, and a write's 201 fields). A count set to 0 is
// written as 0, and a setter called again replaces what it set before. The request of a session,
// of a personal token and of a broker token, a refused or failed request, one whose handler
// panicked after it answered 200, and one its client closed (499) name none of the five, though
// each handler set every one.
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
	// optional notes every field a read's line may carry beside the timings.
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
		// before are fields the line carries ahead of the Inbox fields, and want is the run of
		// Inbox fields the line ends with; an empty want is none of the five.
		before []string
		want   string
	}{
		{name: "a person's 200, every field set with zero counts", kind: KindUser, status: http.StatusOK,
			note: func(ctx context.Context) { optional(ctx); every(ctx) },
			before: []string{" roster_wait_ms=0 ", " message_id=message-1 ", " envoy_envelope_id=envelope-1 ",
				" search_key=0123456789abcdef ", " search_shape=keyword ", " search_fallback=keyword-degraded ",
				" cut=as_of ", " web_build=" + build + " ", " request_id="},
			want: " inbox_dismissed=0 inbox_state=unread inbox_page=first inbox_gated=0 inbox_quoted=0"},
		{name: "a person's 201, the dismissed count alone", kind: KindUser, status: http.StatusCreated,
			note: func(ctx context.Context) {
				NoteFilePickerUpload(ctx, "artifact-1", 2)
				NoteDirectMessage(ctx, "message-2", true)
				NoteInboxDismissed(ctx, 3)
			},
			before: []string{" roster_wait_ms=0 ", " web_build=" + build + " ", " request_id=",
				" upload_source=" + contracts.DispatchFilePickerUploadSource + " artifact_id=artifact-1 artifact_version=2 ",
				" dispatch_message_id=message-2 message_source=" + contracts.DispatchLiveViewMessageSource + " "},
			want: " inbox_dismissed=3"},
		{name: "a person's 204, the state and the page alone", kind: KindUser, status: http.StatusNoContent,
			note: func(ctx context.Context) {
				NoteInboxState(ctx, InboxStateInbox)
				NoteInboxPage(ctx, InboxPageNext)
			},
			before: []string{" roster_wait_ms=0 "},
			want:   " inbox_state=inbox inbox_page=next"},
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
			want: " inbox_dismissed=2 inbox_state=dismissed inbox_page=next inbox_gated=1 inbox_quoted=0"},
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
			})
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
			carries(t, got, fmt.Sprintf(" status=%d ", status))
			if row.panics {
				carries(t, got, " aborted=true")
			}
			carries(t, got, row.before...)
			for _, name := range []string{"inbox_dismissed", "inbox_state", "inbox_page", "inbox_gated", "inbox_quoted"} {
				want := 0
				if strings.Contains(row.want, " "+name+"=") {
					want = 1
				}
				if count := strings.Count(got, " "+name+"="); count != want {
					t.Errorf("access-log line %q names %s %d times, want %d", got, name, count, want)
				}
			}
			if row.want != "" && !strings.HasSuffix(got, row.want) {
				t.Errorf("access-log line %q does not end with the Inbox fields %q", got, row.want)
			}
		})
	}
}

// timingResponseWriter keeps the headers of a 103 separately; httptest.ResponseRecorder treats
// it as final. It also offers ReadFrom as the server's writer does.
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
			}).ServeHTTP(response, request)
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
				if len(ids) != 0 || strings.Contains(got, " request_id=") {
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
	if strings.Count(logged, " request_id=") != 1 {
		t.Fatalf("want one timing ID in the request log: %s", logged)
	}
	carries(t, logged, " request_id="+ids[0])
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
			})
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
			carries(t, got, fmt.Sprintf(" status=%d ", tt.status))
			ids := result.Header.Values(contracts.DispatchTimingIDHeader)
			if (tt.published && len(ids) != 1) || (!tt.published && len(ids) != 0) {
				t.Errorf("response timing IDs = %q, want header: %v", ids, tt.published)
			}
			if tt.joined {
				requireBrowserTimingID(t, ids, got)
			} else if strings.Contains(got, " request_id=") {
				t.Fatalf("nonjoining request logged a timing ID: %s", got)
			}
		})
	}
}

// A method is the caller's own text on a route mounted for every method, so it is clipped too.
func TestAnUnknownMethodIsClipped(t *testing.T) {
	logged := capture(t)
	request := httptest.NewRequest(http.MethodGet, "/r", nil)
	request.Method = strings.Repeat("M", 4*fieldBytes)
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), request)
	if got := line(t, logged); strings.Contains(got, strings.Repeat("M", fieldBytes+1)) {
		t.Fatalf("access-log line keeps more than %d bytes of the method", fieldBytes)
	}
}

// The session id a bearer names is the caller's own text, so the line keeps at most fieldBytes of
// it, as it keeps of the path.
func TestANamedSessionIsClipped(t *testing.T) {
	logged := capture(t)
	long := strings.Repeat("s", 4*fieldBytes)
	Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSession, long)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
	got := line(t, logged)
	carries(t, got, `caller=`+strings.Repeat("s", fieldBytes)+" ")
	if strings.Contains(got, strings.Repeat("s", fieldBytes+1)) {
		t.Fatalf("access-log line keeps more than %d bytes of the named session", fieldBytes)
	}
}

// Caller answers whom the authentication layer noted on the request, as the line names them, so
// a search's record names the caller its request's line does: the last noting wins and a noting
// on a detached context changes nothing. A request nothing was noted on, a context Detached masks
// and one no request made answer KindAnonymous and "", which is what the line of a request nothing
// was noted on names.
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
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/search", nil))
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

// Clip is the cut the line makes of the text a caller wrote, so a store that keeps that text
// beside the line (a search's record: its client and its caller id) keeps what the line names. A
// user agent and a named session of 300 bytes, a three-byte character across byte fieldBytes, are
// each logged as Clip of the text sent: its first fieldBytes less the character the cut splits.
func TestClipIsWhatTheRequestLineLogs(t *testing.T) {
	sent := strings.Repeat("a", fieldBytes-1) + "€" + strings.Repeat("b", 300-fieldBytes-2)
	if len(sent) != 300 {
		t.Fatalf("the text sent is %d bytes, want 300", len(sent))
	}
	if got, want := Clip(sent), sent[:fieldBytes-1]; got != want {
		t.Fatalf("Clip of 300 bytes with a character across byte %d = %q, want its first %d bytes %q", fieldBytes, got, fieldBytes-1, want)
	}
	logged := capture(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	request.Header.Set("User-Agent", sent)
	Handler("/api/v1/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSession, sent)
	})).ServeHTTP(httptest.NewRecorder(), request)
	carries(t, line(t, logged), ` user_agent=`+Clip(sent)+` `, ` caller=`+Clip(sent)+` `)
}

// A page names its build on every request (contracts.DispatchWebBuildHeader) and on its live
// socket's upgrade (contracts.LiveSocketWebBuildParam, since a browser sets no header on a
// websocket), and the line writes it as web_build, after the timings. The header wins over the
// parameter; the parameter is read only on the live socket's route, so another route's query is
// never parsed for it; a request that names neither carries no field and no other query parameter;
// and the value, the caller's own text, is clipped to fieldBytes.
func TestTheLineNamesThePagesBuild(t *testing.T) {
	long := strings.Repeat("b", 4*fieldBytes)
	for _, row := range []struct {
		name, route, target, header string
		want                        []string
		absent                      []string
	}{
		{name: "a request's header", route: "/r", target: "/r", header: "/assets/index-a.js",
			want: []string{` github_calls=0 web_build=/assets/index-a.js`}},
		{name: "a socket's parameter", route: LiveSocketRoute, target: "/ws/live?web_build=%2Fassets%2Findex-b.js",
			want: []string{` github_calls=0 web_build=/assets/index-b.js`}},
		{name: "the parameter on another route", route: "/r", target: "/r?web_build=%2Fassets%2Findex-b.js",
			absent: []string{"web_build=", "index-b"}},
		{name: "the header over the parameter", route: LiveSocketRoute, target: "/ws/live?web_build=other", header: "/assets/index-a.js",
			want: []string{` web_build=/assets/index-a.js`}, absent: []string{"other"}},
		{name: "neither", route: "/r", target: "/r?q=hidden-query", absent: []string{"web_build=", "hidden-query"}},
		{name: "a long header", route: "/r", target: "/r", header: long,
			want: []string{` web_build=` + strings.Repeat("b", fieldBytes)}, absent: []string{strings.Repeat("b", fieldBytes+1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(http.MethodGet, row.target, nil)
			if row.header != "" {
				request.Header.Set("Dispatch-Web-Build", row.header)
			}
			Handler(row.route, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), request)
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

// valueOf is the value of the field key of an access-log line as slog's text handler writes it,
// unquoted where the handler quoted it, and whether the line carries the field at all.
func valueOf(t *testing.T, line, key string) (string, bool) {
	t.Helper()
	match := regexp.MustCompile(`(?:^| )` + regexp.QuoteMeta(key) + `=("(?:[^"\\]|\\.)*"|[^ ]*)`).FindStringSubmatch(line)
	if match == nil {
		return "", false
	}
	if !strings.HasPrefix(match[1], `"`) {
		return match[1], true
	}
	value, err := strconv.Unquote(match[1])
	if err != nil {
		t.Fatalf("access-log line %q quotes %s as %s, which does not unquote: %v", line, key, match[1], err)
	}
	return value, true
}

// Every line names its request's query keys as query_keys: each distinct name once, as the server
// reads the query (an escaped name is its unescaped one, a name sent without a value is a name),
// sorted and comma-joined, and never a value. The names are the caller's own text, so the field
// is clipped as every such field is (Clip). A request with no query, or an empty one, carries no
// field.
func TestTheRequestLineNamesItsQueryKeysAndNoValue(t *testing.T) {
	var long []string
	for index := range 40 {
		long = append(long, fmt.Sprintf("key-%02d-kkkk", index))
	}
	longQuery := url.Values{}
	for _, key := range long {
		longQuery.Add(key, "value-of-"+key)
	}
	if joined := strings.Join(long, ","); len(joined) <= fieldBytes {
		t.Fatalf("the long query's names join to %d bytes, want more than %d so the field is clipped", len(joined), fieldBytes)
	}
	for _, row := range []struct {
		name, target, want string
		carried            bool
	}{
		{name: "repeated, escaped and bare names", carried: true, want: "label,open,project,status",
			target: "/api/v1/issues?status=value-one&project=value-two&status=value-three&%6Cabel=value-four&open"},
		{name: "no query", target: "/api/v1/issues"},
		{name: "an empty query", target: "/api/v1/issues?"},
		{name: "more names than the field keeps", carried: true, want: Clip(strings.Join(long, ",")),
			target: "/api/v1/issues?" + longQuery.Encode()},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			Handler("/api/v1/issues", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, row.target, nil))
			got := line(t, logged)
			keys, carried := valueOf(t, got, "query_keys")
			if carried != row.carried || keys != row.want {
				t.Fatalf("access-log line %q names query_keys %q (carried %v), want %q (carried %v)", got, keys, carried, row.want, row.carried)
			}
			if strings.Contains(got, "value-") {
				t.Fatalf("access-log line %q carries a value of its query", got)
			}
			accesslogtest.Timings(t, got)
		})
	}
}

// The two issue lists of /api/v2 name the page of a continued list on their line
// (dispatch://INFRA-7641 plan section 5): continuation=later on a request whose query holds
// page_token, whatever else it holds, an empty one or one beside continuation=true among them, and
// continuation=first on one whose query holds no page_token and continuation=true. The field comes
// after every field the line carried before it, on a request its handler answered and on one it
// refused alike, since the recorder reads the query itself, as it reads query_keys. A query with
// continuation=false, or with neither key, carries no field; so does a request to another route
// whose query holds either key; and no line names the value of page_token.
//
// Base verdict: fails at the base commit (no line names the continuation's page).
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
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, row.target, nil))
			got := line(t, logged)
			page, carried := valueOf(t, got, "continuation")
			if carried != (row.want != "") || page != row.want {
				t.Fatalf("access-log line %q names continuation %q (carried %v), want %q (carried %v)", got, page, carried, row.want, row.want != "")
			}
			if carried && !strings.HasSuffix(got, " continuation="+row.want) {
				t.Errorf("access-log line %q does not end with continuation=%s, after the fields it carried before", got, row.want)
			}
			carries(t, got, " status="+strconv.Itoa(row.status)+" ")
			if strings.Contains(got, token) {
				t.Errorf("access-log line %q carries the value of page_token", got)
			}
			accesslogtest.Timings(t, got)
		})
	}
}

// streamFields are the fields a streamed answer's line may carry: an answer that does not stream
// carries none of them.
var streamFields = []string{"stream_hold_start_ms", "stream_hold_ms", "stream_fetches", "first_byte_ms", "stream_end"}

// streamStart is the moment each stand-in stream's request starts on its fake clock, and every
// moment the stand-in reports is an offset from it, so the line's milliseconds are exact.
var streamStart = time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)

// standInStream is a stream as the line sees it: a handler that says it streams, takes its
// connection 2 ms into the request, fetches its first block 3 ms later, writes its first issue at
// 10 ms and fetches again at 17 ms. Where rowsAfter, that fetch returned a row: the stream says
// so, writes it and fetches its last, empty block at 21 ms, three fetches in all (B+1 rows or
// more); else that fetch returned none and was its last, two in all (B rows, or fewer, in the one
// block the first fetch read). It writes the list's end, gives its connection back at 24 ms and
// returns at 30 ms. The moments are the fake's, which the line is timed on (HandlerFuncOn).
func standInStream(fake *clocktest.Fake, rowsAfter bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream := StartStream(r.Context())
		fake.Advance(2 * time.Millisecond)
		stream.Hold()
		fake.Advance(3 * time.Millisecond)
		stream.Fetched()
		fake.Advance(5 * time.Millisecond)
		_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
		fake.Advance(7 * time.Millisecond)
		stream.Fetched()
		if rowsAfter {
			stream.RowsAfterFirstWrite()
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

// abortingStream is a stream that ends early once its first issue is written and a later fetch
// returned a row: end records the cause (or none) on the line, the stream gives its connection
// back as every exit does, and it panics with http.ErrAbortHandler, so net/http drops the
// connection and the client reads a body cut before its end.
func abortingStream(fake *clocktest.Fake, end func(w http.ResponseWriter, r *http.Request, stream Stream)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream := StartStream(r.Context())
		fake.Advance(2 * time.Millisecond)
		stream.Hold()
		defer stream.Release()
		stream.Fetched()
		fake.Advance(8 * time.Millisecond)
		_, _ = io.WriteString(w, `[{"key":"PA-1"}`)
		fake.Advance(7 * time.Millisecond)
		stream.Fetched()
		stream.RowsAfterFirstWrite()
		end(w, r, stream)
		fake.Advance(3 * time.Millisecond)
		panic(http.ErrAbortHandler)
	}
}

// serveStream serves one GET of target through HandlerFuncOn on fake with handler, on a context
// the handler can end (cancel, its client's close), and answers the one line it wrote. A handler
// that panics must panic with http.ErrAbortHandler, which reaches net/http.
func serveStream(t *testing.T, logged *lockedBuffer, fake *clocktest.Fake, target string, handler func(cancel func()) http.HandlerFunc) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	request := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	func() {
		defer func() {
			if recovered := recover(); recovered != nil && recovered != http.ErrAbortHandler {
				t.Fatalf("the stand-in stream panicked with %v, want http.ErrAbortHandler", recovered)
			}
		}()
		HandlerFuncOn("/api/v1/issues", handler(cancel), fake, nil).ServeHTTP(httptest.NewRecorder(), request)
	}()
	return line(t, logged)
}

// A streamed answer's line says what the stream reported of itself (StartStream), after the four
// timings, so status, elapsed_ms and bytes stay one run: when the stream took its connection
// (stream_hold_start_ms, from the request's start) and how long it held it (stream_hold_ms), how
// many blocks it fetched (stream_fetches), on every streamed line; first_byte_ms, from the
// request's start to the first body byte the recorder passed on, only where the stream reported a
// fetch after its first issue's write that returned a row, so an empty answer and one of a single
// block, whose last fetch returns none, carry none; and stream_end on an early end, beside the
// aborted=true of its http.ErrAbortHandler. The first byte is the recorder's own reading: an inner
// layer that holds the stream's first write moves it to the moment the layer passes it on, and a
// stream whose bytes never reached the recorder names none. A stream records the write deadline it
// set on its connection (Stream.Deadline, on the real clock as a connection's deadline is): a
// cancel of the request's context at or after it is the server's timeout, stream_end=timeout with
// aborted=true and never 499, and MarkClosedByClient and ClosedByClient answer false for it; a
// cancel before it is the client's close, 499 with no aborted and no stream_end. An answer that
// does not stream, and a stream noted on a context Detached masks or one no request made, carry
// no stream field.
func TestAStreamedAnswersLineHoldsItsFirstByteAndItsHold(t *testing.T) {
	for _, row := range []struct {
		name    string
		handler func(fake *clocktest.Fake, cancel func()) http.HandlerFunc
		// want are fields the line names with these values, present fields it names with any
		// value, and absent fields it does not name.
		want    map[string]string
		present []string
		absent  []string
	}{
		{name: "a fetch after the first write returned a row (B+1 rows or more)",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc { return standInStream(fake, true) },
			want: map[string]string{"status": "200", "elapsed_ms": "30", "stream_hold_start_ms": "2", "stream_hold_ms": "22",
				"stream_fetches": "3", "first_byte_ms": "10"},
			absent: []string{"stream_end", "aborted"}},
		{name: "no fetch after the first write returned a row (B rows, or fewer)",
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
					stream.Fetched()
					stream.RowsAfterFirstWrite()
					_, _ = held.WriteString(`,{"key":"PA-2"}]` + "\n")
					fake.Advance(4 * time.Millisecond)
					_ = held.Flush()
					stream.Release()
				}
			},
			want:   map[string]string{"first_byte_ms": "21", "stream_fetches": "2", "stream_hold_start_ms": "0", "stream_hold_ms": "21"},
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
					stream.RowsAfterFirstWrite()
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
					if MarkClosedByClient(w) || ClosedByClient(w, fmt.Errorf("fetch the next block: %w", context.Canceled)) || MarkedClosedByClient(r.Context()) {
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
					// The stream cuts its body, so net/http drops the connection rather than end it with
					// a terminal chunk; the line still reads 499 and names no abort.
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
						stream.RowsAfterFirstWrite()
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
			got := serveStream(t, logged, fake, "/api/v1/issues?project=PA", func(cancel func()) http.HandlerFunc { return row.handler(fake, cancel) })
			accesslogtest.Timings(t, got)
			for key, want := range row.want {
				if value, carried := valueOf(t, got, key); !carried || value != want {
					t.Errorf("access-log line %q names %s %q (carried %v), want %q", got, key, value, carried, want)
				}
			}
			for _, key := range row.present {
				if _, carried := valueOf(t, got, key); !carried {
					t.Errorf("access-log line %q does not name %s", got, key)
				}
			}
			for _, key := range row.absent {
				if _, carried := valueOf(t, got, key); carried || strings.Contains(got, key) {
					t.Errorf("access-log line %q carries %s", got, key)
				}
			}
			// The stream's fields come after the four timings, so status, elapsed_ms and bytes
			// stay one run with them.
			timings := strings.Index(got, " roster_wait_ms=")
			for _, key := range streamFields {
				if at := strings.Index(got, " "+key+"="); at >= 0 && at < timings {
					t.Errorf("access-log line %q names %s before the four timings", got, key)
				}
			}
		})
	}
}

// TestTheRequestLineShapesForTheJudge serves one request of each shape the request line gained
// for the issue list, and prints each line as the server writes it (cmd/dispatch's main installs
// slog.NewTextHandler with no options, as capture does), so the load harness's judge parses the
// lines this writer prints. Its fixture is captured from this test:
//
//	cd packages/envoy && go test -count=1 -v -run '^TestTheRequestLineShapesForTheJudge$' ./internal/dispatch/accesslog/ | grep 'msg="dispatch: request"' > loadtest/testdata/accesslog/issue-list-new-shapes.txt
//
// The shapes: a streamed answer with first_byte_ms, stream_hold_ms and stream_fetches; a stream
// that ended early, aborted with http.ErrAbortHandler, with stream_end of each cause (database,
// write, and timeout at the deadline the stream recorded); a stream its client closed, which
// ClosedByClient marks 499; and a line with query_keys. Each line is timed on a fake clock, so its
// milliseconds are those the handler reports; its host, caller and address are placeholders.
func TestTheRequestLineShapesForTheJudge(t *testing.T) {
	type shape struct {
		name, target string
		handler      func(fake *clocktest.Fake, cancel func()) http.HandlerFunc
		carries      []string
	}
	// streamed is a stream of two blocks, the second fetch after its first write returning rows:
	// end, where it is not nil, ends it early after that fetch as abortingStream does.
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
				fake.Advance(7 * time.Millisecond)
				stream.Fetched()
				stream.RowsAfterFirstWrite()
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
			carries: []string{" status=200 ", " stream_hold_start_ms=3 ", " stream_hold_ms=810 ", " stream_fetches=3 ", " first_byte_ms=34"}},
		{name: "a stream that ended at a fetch", target: "/api/v1/issues?project=P01", handler: streamed(aborts(StreamEndDatabase)),
			carries: []string{" stream_end=database ", " aborted=true"}},
		{name: "a stream that ended at a write", target: "/api/v1/issues?project=P01", handler: streamed(aborts(StreamEndWrite)),
			carries: []string{" stream_end=write ", " aborted=true"}},
		{name: "a stream that ended at its bound", target: "/api/v1/issues?project=P01",
			handler: streamed(func(w http.ResponseWriter, stream Stream, cancel func()) {
				stream.Deadline(time.Now().Add(-time.Millisecond))
				cancel()
				if ClosedByClient(w, fmt.Errorf("write the next block: %w", context.Canceled)) {
					t.Error("a cancel after the stream's deadline was taken for its client's close")
				}
				panic(http.ErrAbortHandler)
			}),
			carries: []string{" status=200 ", " stream_end=timeout ", " aborted=true"}},
		{name: "a stream its client closed", target: "/api/v1/issues?project=P01",
			handler: streamed(func(w http.ResponseWriter, _ Stream, cancel func()) {
				cancel()
				if !ClosedByClient(w, fmt.Errorf("fetch the next block: %w", context.Canceled)) {
					t.Error("a cancel before the stream's deadline was not taken for its client's close")
				}
			}),
			carries: []string{" status=499 ", " stream_hold_ms="}},
		{name: "a line with query_keys", target: "/api/v2/issues?changed_after=0&key=P01-1&key=P01-2&ancestor=P01-3",
			handler: func(fake *clocktest.Fake, _ func()) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					Note(r.Context(), KindToken, "person@example.com")
					fake.Advance(12 * time.Millisecond)
					_, _ = io.WriteString(w, `{"items":[],"total":null,"changed_through":0,"changed_complete":true}`+"\n")
				}
			},
			carries: []string{" status=200 ", " query_keys=ancestor,changed_after,key"}},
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
				HandlerFuncOn(route, each.handler(fake, cancel), fake, nil).ServeHTTP(httptest.NewRecorder(), request)
			}()
			got := line(t, logged)
			accesslogtest.Timings(t, got)
			carries(t, got, each.carries...)
			fmt.Println(got)
		})
	}
}

// flushFailing is a response writer whose flush fails with err once failing is set, the way a
// connection that broke while the last bytes of an answer were written does. It counts the
// flushes it was asked for.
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

// Once its handler returns, an answer that is already on the wire or that no longer fits
// net/http's buffer is flushed before its line is written (serveLogged), and a flush that fails is
// an early end, not a whole answer: the line reads aborted=true and the panic with
// http.ErrAbortHandler reaches net/http, which drops the connection. On a streamed answer the line
// also names stream_end=write. A client that closed the request before the flush is logged 499
// instead, with no abort. A writer that cannot flush at all (http.ErrNotSupported) leaves the
// answer whole, and the flush that succeeds changes nothing of the line. An answer that fits the
// buffer, which no layer flushed, is not flushed at all: net/http sends it with its
// Content-Length once the handler returns (TestASmallAnswerKeepsItsContentLengthAndALargeOneStaysChunked).
func TestAFailedLastFlushIsAnEarlyEndAndAClientsCloseIs499(t *testing.T) {
	large := strings.Repeat("x", bufferBeforeChunkingSize+1)
	for _, row := range []struct {
		name string
		// handler writes the answer, and fail makes the flush after it fail.
		handler func(fail func(), cancel func()) http.HandlerFunc
		// plain serves the request through a writer with no flush of its own.
		plain bool
		// flushes is how many flushes the writer was asked for.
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
					_, _ = io.WriteString(w, large[:bufferBeforeChunkingSize])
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
				HandlerFunc("/api/v1/issues", row.handler(func() { inner.failing = true }, cancel)).ServeHTTP(served, request)
			}()
			if aborted := recovered == http.ErrAbortHandler; aborted != row.aborted || (recovered != nil && !aborted) {
				t.Errorf("the handler panicked with %v, want http.ErrAbortHandler: %v", recovered, row.aborted)
			}
			if !row.plain && inner.flushes != row.flushes {
				t.Errorf("the writer was asked for %d flushes, want %d", inner.flushes, row.flushes)
			}
			got := line(t, logged)
			for key, want := range row.want {
				if value, carried := valueOf(t, got, key); !carried || value != want {
					t.Errorf("access-log line %q names %s %q (carried %v), want %q", got, key, value, carried, want)
				}
			}
			for _, key := range row.absent {
				if _, carried := valueOf(t, got, key); carried {
					t.Errorf("access-log line %q carries %s", got, key)
				}
			}
		})
	}
}

// Reading the last flush must not change how an answer is framed. Through a real server, an
// answer of at most net/http's buffer (bufferBeforeChunkingSize bytes) arrives with a
// Content-Length equal to its body and no chunked Transfer-Encoding, as it did before the line
// read a flush, and one over the buffer, or one a handler flushed itself, is chunked, as it was.
func TestASmallAnswerKeepsItsContentLengthAndALargeOneStaysChunked(t *testing.T) {
	for _, row := range []struct {
		name    string
		size    int
		flushed bool
		chunked bool
	}{
		{name: "a three byte answer", size: 3},
		{name: "an answer of exactly the buffer's size", size: bufferBeforeChunkingSize},
		{name: "an answer one byte over the buffer", size: bufferBeforeChunkingSize + 1, chunked: true},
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
			}))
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

// A handler's flush starts the answer, as the implicit 200 of a first write would, only where the
// writer beneath the line can flush: through one that cannot, the flush answers
// http.ErrNotSupported and sends nothing, so the status the handler writes after it is the
// answer's and the line's. Through one that can, unwrapped or not, the flush sends the 200 and a
// later status changes neither.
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
			}).ServeHTTP(row.writer(), httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil))
			got := line(t, logged)
			if status, _ := valueOf(t, got, "status"); status != row.status {
				t.Errorf("access-log line %q names status %q, want %q", got, status, row.status)
			}
		})
	}
}

// Route metadata follows the same recorder through normal, keyed and websocket contexts.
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
			}))
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/concrete-path?value=private", nil))
		})
	}
}

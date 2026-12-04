package accesslog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// lockedBuffer is a log sink a handler's goroutines may write while the test reads it.
type lockedBuffer = logtest.Buffer

// capture sends the access line to a buffer for the test's lifetime. The line's output is
// process-wide (SetOutput), so a test that captures it runs beside no other.
func capture(t *testing.T) *lockedBuffer {
	t.Helper()
	logged := &lockedBuffer{}
	t.Cleanup(SetOutput(logged))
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

// carries fails t for each want, a `key=value` pair, that the JSON line got does not hold: the
// member key of the line, read as text (accesslogtest.Field), is value.
func carries(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		key, value, _ := strings.Cut(w, "=")
		if field := accesslogtest.Field(got, key); field != value {
			t.Errorf("access-log line %q has %s = %q, want %q", got, key, field, value)
		}
	}
}

// members is the JSON members of an access-log line, each as encoding/json decodes it.
func members(t *testing.T, line string) map[string]any {
	t.Helper()
	var read map[string]any
	if err := json.Unmarshal([]byte(line), &read); err != nil {
		t.Fatalf("access-log line %q is no JSON object: %v", line, err)
	}
	return read
}

// memberOrder is the keys of the JSON object line, in the order the line writes them.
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
	if got := line(t, logged); strings.Contains(got, `"aborted"`) {
		t.Fatalf("access-log line %q is marked aborted", got)
	}
}

// A request that waits on nothing writes its four timings as 0: they are on every line, right
// after bytes and before the fields a line may leave out, so status, elapsed_ms and bytes stay
// next to each other.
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
	carries(t, got, "bytes=5", "db_ms=0", "db_calls=0", "db_wait_ms=0", "roster_wait_ms=0", "credential=shared-token")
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
			logged, access := &lockedBuffer{}, capture(t)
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
		"token, no session": {first: KindToken, firstID: "ada@example.com", want: []string{`caller_kind=token`, `caller=ada@example.com`}, absent: "credential"},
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
			if _, present := members(t, got)[test.absent]; test.absent != "" && present {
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
	carries(t, got, `path=/api/v1/issues/a%2Fb%3Ftoken%3Dsecret`, `address=203.0.113.9`, `peer=192.0.2.1`, `user_agent=dispatch-cli/1.0`)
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
			carries(t, got, `host=`+row.want)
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
	carries(t, got, `method=POST`, `route=`+RefusedRoute, `path=/api/v1/issues`, `caller_kind=anonymous`, `host=B.Example.Test:8443`,
		`address=127.0.0.1`, `peer=127.0.0.1`, `user_agent=dispatch-cli/1.0`, `status=400`, `bytes=7`)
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
	carries(t, got, `search_key=0123456789abcdef`, `search_shape=meaning-every+broadened`)
	for _, forbidden := range []string{"fedcba9876543210", "keyword", "hidden-query"} {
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
	carries(t, got, `caller=`+strings.Repeat("s", fieldBytes))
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
	carries(t, line(t, logged), `user_agent=`+Clip(sent), `caller=`+Clip(sent))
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

// A request's line is one JSON object the Cloud Logging handler writes: one line ending in a
// newline, with message, severity INFO and time in UTC, and neither of slog's own keys for the
// first two (msg, level).
func TestTheLineIsOneJSONObjectOfTheCloudHandler(t *testing.T) {
	logged := capture(t)
	before := time.Now()
	Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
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

// Each member the line writes, with its JSON type: a number for the status, the time it took, the
// bytes and the four timings, true for aborted, and text for the rest. A request that notes
// nothing writes the 16 fields of every line and no other member, in the order of the table; one
// that notes everything writes the members a line may leave out after them, in the order of the
// table too.
func TestEveryFieldOfTheLineIsAMember(t *testing.T) {
	const number, text, truth = "number", "text", "true"
	every := []struct{ key, kind string }{
		{"method", text}, {"route", text}, {"path", text}, {"caller_kind", text}, {"caller", text},
		{"host", text}, {"address", text}, {"peer", text}, {"user_agent", text},
		{"status", number}, {"elapsed_ms", number}, {"bytes", number}, {"db_ms", number},
		{"db_calls", number}, {"db_wait_ms", number}, {"roster_wait_ms", number},
		{"credential", text}, {"search_key", text}, {"search_shape", text}, {"search_fallback", text},
		{"cut", text}, {"web_build", text}, {"aborted", truth},
	}
	const fields = 16
	check := func(t *testing.T, got string, rows []struct{ key, kind string }) {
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
		Handler("/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		check(t, line(t, logged), every[:fields])
	})
	t.Run("a request that notes everything", func(t *testing.T) {
		logged := capture(t)
		request := httptest.NewRequest(http.MethodGet, "/r", nil)
		request.Header.Set("Dispatch-Web-Build", "/assets/index-a.js")
		func() {
			defer func() { _ = recover() }()
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Note(r.Context(), KindSharedToken, "")
				Note(r.Context(), KindSession, "session-0123456789abcdef")
				NoteSearch(r.Context(), "0123456789abcdef", "meaning-every")
				NoteSearchFallback(r.Context(), "keyword")
				NoteCut(r.Context(), CutFromAsOf)
				TimingOf(r.Context()).AddDatabase(3*time.Millisecond, 2)
				_, _ = w.Write([]byte("partial"))
				panic(http.ErrAbortHandler)
			})).ServeHTTP(httptest.NewRecorder(), request)
		}()
		check(t, line(t, logged), every)
	})
}

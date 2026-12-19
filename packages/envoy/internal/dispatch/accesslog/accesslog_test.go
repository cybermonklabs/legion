package accesslog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

// line is the one access-log line logged holds. A request that wrote none leaves every field a row
// reads off its line UNKNOWN, and the row fails saying so.
func line(t *testing.T, logged *lockedBuffer) string {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) == 0 {
		t.Fatalf("UNKNOWN: the request wrote no access-log line (msg=%q), so no field of its line can be read", Message)
	}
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

// A page names its build on every request (contracts.DispatchWebBuildHeader) and on its two
// sockets' upgrades, the live socket's and a document's (contracts.LiveSocketWebBuildParam, since a
// browser sets no header on a websocket), and the line writes it as web_build, after the timings.
// The header wins over the parameter; the parameter is read only on the two sockets' routes, so
// another route's query is never parsed for it; a request that names neither carries no field and
// no other query parameter; and the value, the caller's own text, is clipped to fieldBytes.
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
		{name: "a document socket's parameter", route: DocumentSocketRoute, target: "/ws/doc/room-1?schema_version=12&web_build=%2Fassets%2Findex-c.js",
			want: []string{` github_calls=0 web_build=/assets/index-c.js`}, absent: []string{"schema_version"}},
		{name: "the parameter on another route", route: "/r", target: "/r?web_build=%2Fassets%2Findex-b.js",
			absent: []string{"web_build=", "index-b"}},
		{name: "the header over the parameter", route: LiveSocketRoute, target: "/ws/live?web_build=other", header: "/assets/index-a.js",
			want: []string{` web_build=/assets/index-a.js`}, absent: []string{"other"}},
		{name: "the header over the document socket's parameter", route: DocumentSocketRoute, target: "/ws/doc/room-1?web_build=other", header: "/assets/index-a.js",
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

// field is one key=value pair a row expects an access-log line to carry.
type field struct{ key, value string }

// keysOf is the keys of fields, in their order.
func keysOf(fields []accesslogtest.Field) []string {
	keys := make([]string, len(fields))
	for index, field := range fields {
		keys[index] = field.Key
	}
	return keys
}

// requireFieldsAfterTimings fails t unless line holds status, elapsed_ms and bytes next to each
// other, as a production look reads them (accesslogtest.Timings), and, after github_calls, which
// every line writes right after the four timings, exactly the fields want names, in want's order,
// each with the value want gives it; a want with no value takes any value.
func requireFieldsAfterTimings(t *testing.T, line string, want ...field) {
	t.Helper()
	fields := accesslogtest.Fields(t, line)
	keys := keysOf(fields)
	status := slices.Index(keys, "status")
	if status < 0 || !slices.Equal(keys[status:min(status+3, len(keys))], []string{"status", "elapsed_ms", "bytes"}) {
		t.Errorf("access-log line %q holds its fields %v, want status, elapsed_ms and bytes next to each other", line, keys)
	}
	timings := slices.Index(keys, "github_calls")
	if timings < 0 {
		t.Fatalf("access-log line %q holds no github_calls", line)
	}
	after := fields[timings+1:]
	wanted := make([]string, len(want))
	for index, field := range want {
		wanted[index] = field.key
	}
	if got := keysOf(after); !slices.Equal(got, wanted) {
		t.Errorf("access-log line %q holds %v after github_calls, want %v", line, got, wanted)
		return
	}
	for index, wanted := range want {
		if wanted.value != "" && after[index].Value != wanted.value {
			t.Errorf("access-log line %q holds %s=%q, want %q", line, wanted.key, after[index].Value, wanted.value)
		}
	}
}

// A page names its browser, its tab and the purpose of each request it makes (Dispatch-Web-Browser,
// Dispatch-Web-Tab and Dispatch-Web-Read) beside its build, and its two sockets' upgrades name the
// browser and the tab in the query (web_browser and web_tab), since a browser sets no header on a
// websocket. The line writes them as web_browser, web_tab and web_read, in that order, after
// web_build and before started_at, which every line writes: nothing comes between github_calls
// and web_build, and status, elapsed_ms and bytes stay next to each other. The header wins over the
// parameter, on the live socket's route and on a document socket's alike; the parameters are read on
// those two routes alone, so another route's query is never parsed for them, and the read is a
// header alone, never a parameter; a request that names none of them carries none of the three; and
// each value, the caller's own text, is clipped to fieldBytes.
func TestTheLineNamesTheBrowserTheTabAndTheRead(t *testing.T) {
	long := strings.Repeat("v", 4*fieldBytes)
	clipped := strings.Repeat("v", fieldBytes)
	started := field{key: "started_at"}
	for _, row := range []struct {
		name, route, target string
		header              map[string]string
		// want is every field the line holds after github_calls, in its order.
		want   []field
		absent []string
	}{
		{name: "a request's headers", route: "/api/v1/issues", target: "/api/v1/issues",
			header: map[string]string{"Dispatch-Web-Build": "/assets/index-a.js", "Dispatch-Web-Browser": "browser-a", "Dispatch-Web-Tab": "tab-a", "Dispatch-Web-Read": "background"},
			want:   []field{{"web_build", "/assets/index-a.js"}, {"web_browser", "browser-a"}, {"web_tab", "tab-a"}, {"web_read", "background"}, started}},
		{name: "a read alone", route: "/api/v1/issues", target: "/api/v1/issues",
			header: map[string]string{"Dispatch-Web-Read": "initial"},
			want:   []field{{"web_read", "initial"}, started}},
		{name: "the live socket's parameters", route: LiveSocketRoute,
			target: "/ws/live?web_build=%2Fassets%2Findex-b.js&web_browser=browser-b&web_tab=tab-b",
			want:   []field{{"web_build", "/assets/index-b.js"}, {"web_browser", "browser-b"}, {"web_tab", "tab-b"}, started}},
		{name: "a document socket's parameters", route: DocumentSocketRoute,
			target: "/ws/doc/room-1?schema_version=12&schema_creatable=12&web_build=%2Fassets%2Findex-c.js&web_browser=browser-c&web_tab=tab-c",
			want:   []field{{"web_build", "/assets/index-c.js"}, {"web_browser", "browser-c"}, {"web_tab", "tab-c"}, started},
			absent: []string{"schema_"}},
		{name: "the headers over the live socket's parameters", route: LiveSocketRoute,
			target: "/ws/live?web_browser=parameter-browser&web_tab=parameter-tab",
			header: map[string]string{"Dispatch-Web-Browser": "header-browser", "Dispatch-Web-Tab": "header-tab"},
			want:   []field{{"web_browser", "header-browser"}, {"web_tab", "header-tab"}, started},
			absent: []string{"parameter-"}},
		{name: "the headers over a document socket's parameters", route: DocumentSocketRoute,
			target: "/ws/doc/room-1?web_browser=parameter-browser&web_tab=parameter-tab",
			header: map[string]string{"Dispatch-Web-Browser": "header-browser", "Dispatch-Web-Tab": "header-tab"},
			want:   []field{{"web_browser", "header-browser"}, {"web_tab", "header-tab"}, started},
			absent: []string{"parameter-"}},
		{name: "a read parameter on a socket", route: LiveSocketRoute, target: "/ws/live?web_read=background&web_browser=browser-d",
			want:   []field{{"web_browser", "browser-d"}, started},
			absent: []string{"web_read=", "background"}},
		{name: "the parameters on another route", route: "/api/v1/issues",
			target: "/api/v1/issues?web_build=build-e&web_browser=browser-e&web_tab=tab-e&web_read=write",
			want:   []field{started},
			absent: []string{"web_build=", "web_browser=", "web_tab=", "web_read=", "build-e", "browser-e", "tab-e"}},
		{name: "none", route: "/r", target: "/r?q=hidden-query",
			want:   []field{started},
			absent: []string{"web_browser=", "web_tab=", "web_read=", "hidden-query"}},
		{name: "long headers", route: "/r", target: "/r",
			header: map[string]string{"Dispatch-Web-Browser": long, "Dispatch-Web-Tab": long, "Dispatch-Web-Read": long},
			want:   []field{{"web_browser", clipped}, {"web_tab", clipped}, {"web_read", clipped}, started},
			absent: []string{clipped + "v"}},
		{name: "long socket parameters", route: DocumentSocketRoute, target: "/ws/doc/room-1?web_browser=" + long + "&web_tab=" + long,
			want:   []field{{"web_browser", clipped}, {"web_tab", clipped}, started},
			absent: []string{clipped + "v"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(http.MethodGet, row.target, nil)
			for name, value := range row.header {
				request.Header.Set(name, value)
			}
			Handler(row.route, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), request)
			got := line(t, logged)
			requireFieldsAfterTimings(t, got, row.want...)
			for _, absent := range row.absent {
				if strings.Contains(got, absent) {
					t.Errorf("access-log line %q carries %q", got, absent)
				}
			}
		})
	}
}

// startedAtShape is started_at as the line writes it: RFC 3339 with its date and milliseconds, in
// UTC.
var startedAtShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// The line names the commit of the process that answers the request as server_commit: the commit
// cmd/dispatch registers in its server_processes row, which ServedBy, around the whole server, hands
// every request it serves, so the line of a request refused before any route read it (Refused)
// names it too. Nothing a request carries sets it: a commit a request names, in a header
// (Dispatch-Server-Commit, or a plausible X-Server-Commit) or in a socket's query, is a commit no
// process holds, and the line never names it. A process with no commit, a build the image did not
// stamp, names none, as a handler ServedBy does not serve names none.
//
// Every line names started_at, the moment its request started on the clock its elapsed_ms is read
// on, in UTC, with its date and its milliseconds: a request a fake clock starts at 09:30:15.123456789
// in UTC+5 and holds for 1500 ms writes started_at=2026-12-05T04:30:15.123Z and elapsed_ms=1500, where
// its end would be 04:30:16.623Z. server_commit and started_at come after the page's fields, in that
// order, and only aborted after them.
func TestTheLineNamesTheAnsweringProcessesCommit(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const forged = "fedcba9876543210fedcba9876543210fedcba98"
	start := time.Date(2026, time.December, 5, 9, 30, 15, 123_456_789, time.FixedZone("UTC+5", 5*60*60))
	const startedAt = "2026-12-05T04:30:15.123Z"
	held := func(fake *clocktest.Fake) http.HandlerFunc {
		return func(http.ResponseWriter, *http.Request) { fake.Advance(1500 * time.Millisecond) }
	}
	for _, row := range []struct {
		name, target string
		// serve is the server the row's request reaches, its line's clock a fake standing at start.
		serve func(fake *clocktest.Fake) http.Handler
		// want is every field the line holds after github_calls, in its order.
		want []field
	}{
		{name: "the answering process's commit", target: "/api/v1/issues",
			serve: func(fake *clocktest.Fake) http.Handler {
				return ServedBy(commit, HandlerOn("/api/v1/issues", held(fake), fake, nil))
			},
			want: []field{{"web_read", "interactive"}, {"server_commit", commit}, {"started_at", startedAt}}},
		{name: "a socket whose query names a commit", target: "/ws/live?server_commit=" + forged,
			serve: func(fake *clocktest.Fake) http.Handler {
				return ServedBy(commit, HandlerOn(LiveSocketRoute, held(fake), fake, nil))
			},
			want: []field{{"web_read", "interactive"}, {"server_commit", commit}, {"started_at", startedAt}}},
		{name: "a process with no commit", target: "/api/v1/issues",
			serve: func(fake *clocktest.Fake) http.Handler {
				return ServedBy("", HandlerOn("/api/v1/issues", held(fake), fake, nil))
			},
			want: []field{{"web_read", "interactive"}, {"started_at", startedAt}}},
		{name: "a handler ServedBy does not serve", target: "/api/v1/issues",
			serve: func(fake *clocktest.Fake) http.Handler { return HandlerOn("/api/v1/issues", held(fake), fake, nil) },
			want:  []field{{"web_read", "interactive"}, {"started_at", startedAt}}},
		{name: "a handler that panics", target: "/api/v1/issues",
			serve: func(fake *clocktest.Fake) http.Handler {
				return ServedBy(commit, HandlerOn("/api/v1/issues", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					fake.Advance(1500 * time.Millisecond)
					panic(http.ErrAbortHandler)
				}), fake, nil))
			},
			want: []field{{"web_read", "interactive"}, {"server_commit", commit}, {"started_at", startedAt}, {"aborted", "true"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			request := httptest.NewRequest(http.MethodGet, row.target, nil)
			request.Header.Set("Dispatch-Web-Read", "interactive")
			request.Header.Set("Dispatch-Server-Commit", forged)
			request.Header.Set("X-Server-Commit", forged)
			func() {
				defer func() {
					if recovered := recover(); recovered != nil && recovered != http.ErrAbortHandler {
						panic(recovered)
					}
				}()
				row.serve(clocktest.New(start)).ServeHTTP(httptest.NewRecorder(), request)
			}()
			got := line(t, logged)
			if strings.Contains(got, forged) {
				t.Errorf("access-log line %q names %s, a commit no process holds, which the request named", got, forged)
			}
			requireFieldsAfterTimings(t, got, row.want...)
			if elapsed, _ := accesslogtest.Value(accesslogtest.Fields(t, got), "elapsed_ms"); elapsed != "1500" {
				t.Errorf("access-log line %q holds elapsed_ms=%s, want the 1500 its clock moved while the request ran", got, elapsed)
			}
		})
	}
	// A request refused before any route read it is timed on the real clock (Refused), so its
	// started_at is read against the real clock's moments around it.
	t.Run("a request refused before any route", func(t *testing.T) {
		logged := capture(t)
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil)
		request.Header.Set("Dispatch-Server-Commit", forged)
		before := time.Now().Truncate(time.Millisecond)
		ServedBy(commit, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Refused(w, r, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
		})).ServeHTTP(httptest.NewRecorder(), request)
		after := time.Now()
		got := line(t, logged)
		fields := accesslogtest.Fields(t, got)
		requireFieldsAfterTimings(t, got, field{"server_commit", commit}, field{key: "started_at"})
		value, _ := accesslogtest.Value(fields, "started_at")
		at, err := time.Parse(time.RFC3339Nano, value)
		if !startedAtShape.MatchString(value) || err != nil || at.Before(before) || at.After(after) {
			t.Errorf("a refused request's line %q holds started_at=%q, want RFC 3339 in UTC with milliseconds, between %s and %s", got,
				value, before.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano))
		}
	})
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

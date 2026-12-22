// Package accesslog writes Dispatch's one line per served request.
//
// The line names the callers behind the requests Dispatch serves, and what each request spent.
// Handler wraps one route and logs, when the request ends, the method, the route pattern (never a
// path's ids alone), the caller the authentication layer resolved and the credential behind it,
// the Host the request was sent to, the address and user agent it came from, the status, the time
// it took and the bytes of body it wrote, how much of that time went to the database, to waits for
// a pooled connection and to reads of the listener's session list, and how many requests it sent
// to GitHub (Timing). The Host is how an operator sees which of the server's addresses each caller
// still uses before one is retired. [Refused] writes the same fields for a request whose forwarded
// address the router rejects before routing.
//
// The line is an INFO write to the process logger, with no access-log setting. In the server the
// write goes synchronously to stderr, so a blocked log pipe stalls the request. Match Message
// whole: the previous-shared-token warning starts with the same words.
//
// The API routes in both versions, the document and live websockets, the sign-in routes and the
// GitHub REST proxy write a line. So does a 404 for an unmatched server path, including a server
// path called with a method no route serves. Dashboard pages and assets, load balancer checks
// on /healthz, startup and liveness checks on /livez, and /metrics scrapes write none.
//
// Before a route runs, the 403 cookie-origin refusal (including a cookie write at a former
// address), the 421 host refusal in local sign-in mode, and ServeMux's 307 for an unclean path or
// a missing trailing slash write none. The 410 for a path under /api/v1 once DISPATCH_API_V1_END
// takes effect writes one, under the route that would have served it or under "unmatched".
// The 400 FORWARDED_FOR_INVALID refusal writes one under [RefusedRoute].
//
// The four timing fields and github_calls are on every line write emits, immediately after bytes
// and before the optional fields, and read zero when nothing was counted; a member's line (Member)
// carries none.
// The priorities production check (packages/dispatch/e2e/acceptance/priorities-production.sh)
// reads user_agent, status, elapsed_ms and bytes as adjacent fields; nothing goes between them.
// With Dispatch's test hooks enabled, a request's line also carries request_started_at: the UTC
// wall-clock time at entry to the server's root handler, independent of the clock for elapsed_ms.
//
// A websocket's heartbeat resolves its caller again on a context [Detached] from the line,
// so the line names the caller the socket was admitted as.
//
// A request served at a past time records where its cut came from (NoteCut): cut=as_of for the
// query's as_of, or cut=token for the cut of the caller's read-only token. A request served at
// no cut carries no cut field. The line never carries the time of the cut.
//
// A signed-in person's successful Inbox request names what it did there: how many threads it
// dismissed (NoteInboxDismissed), the state and the page of a replies read (NoteInboxState,
// NoteInboxPage), and how many rows of an Inbox read carry an approval gate or quote document text
// (NoteInboxGated, NoteInboxQuoted).
//
// The line never carries a token, a cookie, a query string's values, a request body or a response
// body: of the query it names the keys alone (query_keys), each once and sorted. A search's line
// carries the keyed hash of the search in place of its query string (NoteSearch): the key is one
// the server makes when it starts and never writes out, so the hash tells repeats of one search
// apart from other searches and gives a reader no way back to the text. A read of a route that
// reads in more than one form carries the form it was read in (NoteReadShape), which the route
// builds from what it parsed its query into, never from the query's text. An issue list's line
// names the form of its advances filter and never the priority it names (NoteAdvancesForm), and
// the page of a continued list, continuation=first or continuation=later, and never its page_token
// (continuationPage). A streamed answer's line names what the stream reported of itself
// (StartStream): when it took its pooled connection and how long it held it, how many blocks it
// fetched, how long its first byte took where it wrote an issue before it read the list's last
// row, and the cause of an early end. A dashboard page's line carries the build the page names
// (web_build): its request header, or the one query parameter its live socket names it in, since a
// browser sets no header on a websocket.
// A replies read's inbox_state and inbox_page are words the route chose from its parsed query,
// never the query's text. The text in the line a caller wrote - the method, the path, the query's
// keys, the Host, the session id a bearer names, the address a proxy forwarded, the user agent and
// the page's build - is each clipped to fieldBytes without keeping a partial rune (Clip). A
// search's record names the same caller (Caller) and keeps the same cut of shared text a database
// column can store. Where it cannot, the record replaces first and then cuts (searchorigin).
package accesslog

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// The caller kinds the line names, one per way Dispatch authenticates a request.
const (
	// KindUser is a signed-in person, named by their lowercase email.
	KindUser = "user"
	// KindSession is an agent session a bearer named in its request's actor.
	KindSession = "session"
	// KindToken is a personal agent token with no session named, by its owner's email.
	KindToken = "token"
	// KindService is a verified Kubernetes service-account token, by its subject, written
	// `<issuer name>/<subject>` where Dispatch's service-token issuers are named
	// (DISPATCH_OIDC_ISSUER), since two trusted clusters can each run a service account of one name.
	KindService = "service"
	// KindBrokerToken is an access token the secrets broker issued, presented under the DPoP
	// scheme and proved against the key it is bound to, by the person its session acts for, by
	// `service:<service>` for a token that names no person (a machine's, or a job's, whose
	// service is its entry's identity), or, for a results token, by the session of the CI run
	// it was minted for.
	KindBrokerToken = "broker-token"
	// KindSharedToken is the deployment's shared agent token with no session named: it proves
	// no owner, so the line names none.
	KindSharedToken = "shared-token"
	// KindAnonymous is a request no credential was resolved for: a public route, or one
	// refused before its handler ran.
	KindAnonymous = "anonymous"
)

// Message is the line every served request writes. Match it whole (msg="dispatch: request"):
// the previous-shared-token warning's message starts with the same words.
const Message = "dispatch: request"

// RefusedRoute is the route the line of a request refused before any route read it names
// (Refused), as an unmatched path's line names the router's own "unmatched".
const RefusedRoute = "refused"

// LiveSocketRoute is the route of the page's live socket (GET /ws/live), the one route whose line
// reads the page's build off the query (pageBuild), since a browser sets no header on a websocket.
// Package api mounts the socket under it.
const LiveSocketRoute = "/ws/live"

// fieldBytes bounds the caller-written text the line keeps (the request path and a named
// session's id), as the previous-token log bounds the caller fields it writes
// (auth.PreviousTokenCallerBytes).
const fieldBytes = 256

// StatusClientClosed is the status the line gives a request whose client closed it before its
// answer (MarkClosedByClient): nginx's 499. No answer carries it: the request is still answered
// with the status its handler wrote, which reaches the client only where it half-closed and
// still reads.
const StatusClientClosed = 499

// The causes of a stream's early end that its line names as stream_end (Stream.End). A line of
// one also reads aborted=true, since the stream ends its body by panicking with
// http.ErrAbortHandler.
const (
	// StreamEndDatabase is a fetch that failed: the database's error, a fetch over its
	// statement_timeout, or a row the listing could not resolve.
	StreamEndDatabase = "database"
	// StreamEndTimeout is the stream's bound. The line also names it, whatever cause the stream
	// recorded, where the request's context ended at or after the deadline the stream recorded
	// (Stream.Deadline).
	StreamEndTimeout = "timeout"
	// StreamEndWrite is a write of the answer that failed while the request's context was live.
	StreamEndWrite = "write"
)

// The forms of an issue list's advances filter that its line names as advances_form
// (NoteAdvancesForm).
const (
	// AdvancesFormOne is one priority id alone: the list of one priority, which the load harness's
	// report reads a row of its own for.
	AdvancesFormOne = "one"
	// advancesFormKeyword is none, any, or both, and no id.
	advancesFormKeyword = "keyword"
	// advancesFormSeveral is any other set: two ids or more, or an id beside a keyword.
	advancesFormSeveral = "several"
)

// The pages of a continued issue list that its line names as continuation (continuationPage), so
// a reader of the log tells a continued list's first pages and later pages apart, which query_keys
// cannot: it names continuation=false as it names continuation=true.
const (
	// ContinuationFirst is a request to one of the two issue lists of /api/v2 whose query holds no
	// page_token and continuation=true: a first page that asks to keep its list.
	ContinuationFirst = "first"
	// ContinuationLater is a request to one of the two issue lists of /api/v2 whose query holds
	// page_token: a later page of a kept list.
	ContinuationLater = "later"
)

// The routes of the two issue lists of /api/v2, the routes whose line names the page of a
// continued list (continuationPage). Package api mounts them under these patterns.
const (
	issueListRoute        = "/api/v2/issues"
	projectIssueListRoute = "/api/v2/projects/{key}/issues"
)

// callerKey carries the request's recorder, which the authentication layer names the caller on.
// A nil *recorder under it masks the request's recorder (Detached).
type callerKey struct{}

// recorder is one request's response writer and its line's facts. It wraps the server's writer
// rather than replacing it, and carries through the three interfaces Dispatch's handlers take it
// for: Flusher for the body drain's flush of an answer (api.drainingWriter), with FlushError, the
// error of that flush, which http.ResponseController.Flush reads in place of Flusher's none (a
// writer that flushes without it hides a failed flush: serveLogged reads it once the handler
// returns), Hijacker for the websocket upgrade, and ReaderFrom so an artifact download still
// streams through the server's own copy.
type recorder struct {
	http.ResponseWriter
	// route is the registered pattern, shared by access and handler-error lines.
	route string
	// mu guards optional request facts and the caller, which other goroutines can note or read.
	mu   sync.Mutex
	kind string
	id   string
	// credential is the owner or subject a bearer's credential proved, kept when the bearer then
	// names a session (which is text the caller wrote), so the line still says whose credential
	// acted. Empty when the caller is that credential itself, a person, or the shared token.
	credential            string
	messageID             string
	envoyEnvelopeID       string
	envoyStoredAt         time.Time
	pluginReceiptAcceptMS float64
	// advancesForm is the form of an issue list's advances filter (NoteAdvancesForm), "" for none.
	advancesForm string
	// Search fields record the request hash, the primary statement and any fallback.
	searchKey      string
	searchShape    string
	searchFallback string

	// These identify successful conversation writes, never request body fields.
	uploadArtifactID      string
	uploadArtifactVersion int
	directMessageID       string
	liveViewMessage       bool

	status  int
	written int64
	// Browser timing is opt-in. Only the final writer assigns the ID, outside the keyed answer
	// whose headers a replay keeps.
	browserTiming   bool
	browserTimingID string
	// request is the request's own context as net/http gave it, which net/http cancels when the
	// connection stops reading or writing (MarkClosedByClient), and which no layer of Dispatch
	// cancels.
	request context.Context
	// closedByClient is set by MarkClosedByClient, on the handler's goroutine as status is.
	closedByClient bool
	// hijacked is set by Hijack once the handler has taken over the connection, so serveLogged
	// does not flush a hijacked writer after next returns.
	hijacked bool
	// flushed is set by FlushError once a layer has flushed the answer, so the answer is already
	// on the wire (or about to be) and serveLogged reads the flush that follows.
	flushed bool
	// cut is where the request's cut came from (NoteCut).
	cut CutSource
	// timing is what the request spent waiting on others (TimingOf), added from any goroutine.
	timing Timing
	// clock is the clock the request is timed on and start the moment it started there: the line's
	// elapsed_ms, and the moments a stream's line reads (stream), are read against them.
	clock clock.Clock
	start time.Time
	// stream is what a streamed answer said of itself (StartStream), set on the handler's goroutine
	// as status is.
	stream streamFacts
	// readShape is the form a route that reads in more than one form read the request in
	// (NoteReadShape).
	readShape string
	// observer times the request into RequestDurationMetric (WithObserver), sharing the clock and
	// start used by the line. streaming says whether the response streams (streams), set with
	// status once its status and headers are fixed (startResponse). lastWrite is when the reply's
	// last write ended, and observed that the request has been observed, at a streaming response's
	// first byte. source is what ReadFrom hands the server's copy of a streaming response, so it
	// observes at its source's first byte (sourceRead). All of them are the handler's goroutine's,
	// as status is, and none is touched while observer is nil.
	observer  *Observer
	method    string
	streaming bool
	lastWrite time.Time
	observed  bool
	source    sourceRead
	// logger is where the request's line and its closed-by-client line go (HandlerOn), through
	// log: nil is the default logger as it is when the line is written.
	logger *slog.Logger
	// The Inbox fields (NoteInboxDismissed and the setters beside it). Each count has a set flag
	// beside it, so a count noted as 0 is written as 0 and one never noted is not written.
	inboxDismissed, inboxGated, inboxQuoted          int
	inboxDismissedSet, inboxGatedSet, inboxQuotedSet bool
	inboxState                                       InboxState
	inboxPage                                        InboxPage
}

// streamFacts are what a streamed answer's line says of its stream (Stream): the zero value is an
// answer that does not stream, whose line names none of them.
type streamFacts struct {
	// streamed is set by StartStream.
	streamed bool
	// holdStart and holdEnd are when the stream took its pooled connection and gave it back (Hold,
	// Release), on the request's clock.
	holdStart, holdEnd time.Time
	// fetches counts the blocks the stream fetched (Fetched).
	fetches int64
	// firstByte is when the recorder passed on the answer's first body byte, on the request's
	// clock, and rowsAfterFirstWrite the stream's report that a fetch after its first issue's
	// write returned a row (RowsAfterFirstWrite), without which the line names no first byte.
	firstByte           time.Time
	rowsAfterFirstWrite bool
	// end is the cause of an early end the stream recorded (End), "" for none.
	end string
	// deadline is the write deadline the stream set on its connection (Deadline), on the real
	// clock. cancelled sends, once, the real time at which the request's context ended after the
	// deadline was first recorded, which cancelledAt keeps once read; stopWatch ends that watch
	// when the line is written.
	deadline    time.Time
	cancelled   chan time.Time
	cancelledAt time.Time
	stopWatch   func() bool
}

// log is the logger the request's lines are written to: its logger, and slog.Default() while that
// is nil. Each line calls it and nothing keeps its answer, so a nil logger writes where the default
// points at that line.
func (rec *recorder) log() *slog.Logger {
	if rec.logger == nil {
		return slog.Default()
	}
	return rec.logger
}

// Timing is what a request's line counts of the time the request spent waiting on others, so an
// operator can split its elapsed_ms: its database statements, as db_ms and db_calls (the store's
// pool tracer adds each statement's time from its send to its end, and how many it sent), its
// waits for a pooled connection, as db_wait_ms (that tracer again), its reads of the listener's
// session list, as roster_wait_ms (api's readRouteRoster), and its requests to GitHub, as
// github_calls (GitHubTransport). They add through the request's context (TimingOf), so work run
// on another context - the server's lifetime, a background worker's, a context Detached masks -
// adds nothing to the line. That work is the listener fetch behind roster_wait_ms and its write of
// the stored copy (api's readRouteRoster), the work a request hands to the background, which is a
// broadcast's delivery, a question's answering run and the store of display trees (api's
// detachedFrom, each on a context that masks the request's line), and a websocket's heartbeat
// checks of its caller (api's whileCallerResolves). Each add is atomic: statements a request runs
// side by side each add their own time, so db_ms can pass elapsed_ms.
// The time is the real clock's, whatever clock elapsed_ms is read on (HandlerOn), and each sum
// is kept in nanoseconds and cut to milliseconds once, when the line is written.
type Timing struct {
	database    atomic.Int64
	statements  atomic.Int64
	poolWait    atomic.Int64
	rosterWait  atomic.Int64
	githubCalls atomic.Int64
}

// TimingOf is the Timing of the request whose line ctx carries, or nil for a context that carries
// none: one no request made, or one Detached masks. Every method of a nil *Timing does nothing, so
// a caller adds to what it is given without asking first.
func TimingOf(ctx context.Context) *Timing {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return nil
	}
	return &rec.timing
}

// AddDatabase adds one send to the database: spent, from its send to its end, and statements, how
// many statements it sent (one for a statement sent on its own, a batch's count of queries).
func (t *Timing) AddDatabase(spent time.Duration, statements int) {
	if t == nil {
		return
	}
	t.database.Add(int64(spent))
	t.statements.Add(int64(statements))
}

// AddPoolWait adds one wait for a pooled connection.
func (t *Timing) AddPoolWait(waited time.Duration) {
	if t != nil {
		t.poolWait.Add(int64(waited))
	}
}

// AddRosterWait adds one read of the listener's session list.
func (t *Timing) AddRosterWait(waited time.Duration) {
	if t != nil {
		t.rosterWait.Add(int64(waited))
	}
}

// GitHubTransport is base, http.DefaultTransport where base is nil, adding each request it hands
// to base to the github_calls of the request whose line the request's context carries (TimingOf),
// whatever GitHub answers. Each of Dispatch's clients of GitHub sends through it (githubapp.New,
// githuboauth.New), so an answer a client serves from its cache, and a request a rate limit holds
// before it is sent, add nothing, and a revalidation GitHub answers 304 adds one. A shared fetch
// keeps the values of the context of the request that started it (githubapp's ttlCache.get,
// githubapi's responseCache.read), so its requests count on that request's line alone, and on
// none of those that wait on it, while that request still waits on it: the fetch runs on after
// that request stops waiting, and a request it sends once that request's line is written counts
// on no line. A request githubrate.WithoutCounting marks is no request to GitHub (githubapp's
// download of an artifact from the storage GitHub redirects to), and adds nothing.
func GitHubTransport(base http.RoundTripper) http.RoundTripper {
	return gitHubTransport{base: cmp.Or(base, http.DefaultTransport)}
}

type gitHubTransport struct {
	base http.RoundTripper
}

func (t gitHubTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	if timing := TimingOf(ctx); timing != nil && githubrate.Counted(ctx) {
		timing.githubCalls.Add(1)
	}
	return t.base.RoundTrip(request)
}

func (rec *recorder) WriteHeader(status int) {
	// An informational status other than 101 fixes nothing: the final one follows it.
	first := rec.status == 0 && (status >= http.StatusOK || status == http.StatusSwitchingProtocols)
	if first {
		rec.startResponse(status)
	}
	rec.ResponseWriter.WriteHeader(status)
	if first && rec.observer != nil {
		// A 101 is the upgrade's whole answer, so it is the response's first byte; the header of
		// any other stream is not, its first Write, ReadFrom or Flush is.
		if status == http.StatusSwitchingProtocols {
			rec.observeNow()
		}
		rec.sent()
	}
}

// startResponse records the first final status just before the response headers go out, and
// whether the response streams under it and the headers written by now.
func (rec *recorder) startResponse(status int) {
	rec.status = status
	if rec.observer != nil {
		rec.streaming = streams(status, rec.Header())
	}
	if !rec.browserTiming || rec.closedByClient || rec.request.Err() != nil {
		return
	}
	// A browser revalidating a cached response must replace its old timing ID.
	if status != http.StatusNotModified && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		return
	}
	rec.mu.Lock()
	person := rec.kind == KindUser
	rec.mu.Unlock()
	if !person {
		return
	}
	header := rec.Header()
	if len(header.Values(contracts.IdempotencyReplayedHeader)) > 0 {
		return
	}
	rec.browserTimingID = uuid.NewString()
	header.Set(contracts.DispatchTimingIDHeader, rec.browserTimingID)
}

// Write passes body on to the server's writer and counts what it took. On a streamed answer
// (StartStream) the first write that passes a byte on is the answer's first byte, read on the
// request's clock.
func (rec *recorder) Write(body []byte) (int, error) {
	if rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	rec.sending()
	written, err := rec.ResponseWriter.Write(body)
	rec.written += int64(written)
	if written > 0 && rec.stream.streamed && rec.stream.firstByte.IsZero() {
		rec.stream.firstByte = rec.clock.Now()
	}
	rec.sent()
	if err != nil {
		rec.browserTimingID = ""
	}
	return written, err
}

// ReadFrom keeps the server's own copy (sendfile, and its buffer reuse) for a handler that
// streams a body with io.Copy, such as an artifact download.
func (rec *recorder) ReadFrom(body io.Reader) (int64, error) {
	from, ok := rec.ResponseWriter.(io.ReaderFrom)
	var written int64
	var err error
	if !ok || (rec.browserTiming && rec.status == 0) {
		// An implicit timed response starts at the first Write, not on an empty or failed
		// read. Other responses can still use the server's own copy.
		written, err = io.Copy(writerOnly{rec}, body)
	} else {
		if rec.status == 0 {
			rec.startResponse(http.StatusOK)
		}
		source := body
		if rec.observer != nil && rec.streaming && !rec.observed {
			// A stream is observed at the first byte its source yields, before the copy sends it,
			// not on entering the copy: a store's first answer is part of the stream's time, and a
			// source that fails before it yields one leaves the request unobserved, to the line's
			// own status.
			rec.source = sourceRead{rec: rec, body: body}
			source = &rec.source
		}
		written, err = from.ReadFrom(source)
		rec.written += written
		rec.sent()
	}
	if err != nil {
		rec.browserTimingID = ""
	}
	return written, err
}

// writerOnly hides every method of its writer but Write.
type writerOnly struct{ io.Writer }

// FlushError flushes the underlying response writer and returns its error, so
// http.ResponseController.Flush sees failures through this layer. A flush before any write sends
// the implicit 200's headers where the writer beneath can flush, so there it starts the response
// as that write would; through one that cannot, it sends nothing, and the status the handler
// writes after it is still the answer's. It notes that the answer has been flushed, which
// serveLogged's last flush reads.
func (rec *recorder) FlushError() error {
	if !flushes(rec.ResponseWriter) {
		return http.ErrNotSupported
	}
	if rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	rec.flushed = true
	rec.sending()
	err := http.NewResponseController(rec.ResponseWriter).Flush()
	rec.sent()
	return err
}

func (rec *recorder) Flush() {
	_ = rec.FlushError()
}

// flushes reports whether http.ResponseController can flush w: whether w, or a writer it unwraps
// to, has FlushError or Flush, where the controller looks for them.
func flushes(w http.ResponseWriter) bool {
	for {
		switch layer := w.(type) {
		case interface{ FlushError() error }, http.Flusher:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return false
		}
	}
}

// Hijack serves the websocket upgrade, which writes its own answer on the connection it takes.
// The line records the upgrade as the 101 it is; the frames that follow are not its bytes, and
// the request is timed to the upgrade (Observer).
func (rec *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := rec.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buffered, err := hijacker.Hijack()
	if err == nil {
		rec.hijacked = true
		if rec.status == 0 {
			rec.status = http.StatusSwitchingProtocols
		}
	}
	if err == nil && rec.observer != nil {
		rec.streaming = true
		rec.observeNow()
	}
	return conn, buffered, err
}

// sending is the start of a write of the response's bytes: a response that streams is observed at
// its first.
func (rec *recorder) sending() {
	if rec.observer != nil && rec.streaming {
		rec.observeNow()
	}
}

// sent is the end of a write of the response's bytes, which a reply is timed to the last of.
func (rec *recorder) sent() {
	if rec.observer != nil && !rec.observed {
		rec.lastWrite = rec.clock.Now()
	}
}

// observeNow observes a response that streams, at its first byte, once.
func (rec *recorder) observeNow() {
	if rec.observed {
		return
	}
	rec.observed = true
	rec.observer.observe(rec.method, rec.route, rec.status, rec.clock.Now().Sub(rec.start))
}

// sourceRead reads a streaming response's body for the server's copy (ReadFrom) and observes the
// response at the first byte the body yields. It is a field of the recorder, so handing it to the
// copy allocates nothing.
type sourceRead struct {
	rec  *recorder
	body io.Reader
}

func (s *sourceRead) Read(p []byte) (int, error) {
	n, err := s.body.Read(p)
	if n > 0 {
		s.rec.observeNow()
	}
	return n, err
}

// Unwrap gives http.ResponseController the server's own writer, so a handler that moves its
// connection's deadlines reaches it through this wrapper.
func (rec *recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

type requestStartKey struct{}

// RecordRequestStart stamps each request at the server's root handler, where Dispatch installs
// it only when test hooks are enabled. Handler and Refused read the same timestamp.
func RecordRequestStart(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestStartKey{}, time.Now())))
	})
}

// Handler serves one route and logs the request when it ends. route is the route's own pattern
// (`/api/v1/issues/{key}`), mounted once, so the line groups a route's requests together whatever
// ids their paths carry. A handler that panics (an artifact download whose store fails mid-stream
// aborts with http.ErrAbortHandler) still writes its line, marked aborted=true, as the panic
// passes on to net/http, unless the request was marked closed by its client (MarkClosedByClient):
// that line reads 499 and carries no aborted, whether the handler ended its body by panicking or
// not. The time the line records is read on the real clock, and the line goes to the default logger
// as it is when the line is written (HandlerOn). The line's address is the caller's as Dispatch
// keys it (auth.ForwardedAddress).
func Handler(route string, next http.Handler) http.Handler {
	return HandlerOn(route, next, nil, nil)
}

// HandlerOn is Handler timing each request on clk, nil being clock.Real(), and writing its line,
// and the one debug line of a request its client closed (ClosedByClient), to logger, nil being
// the default logger as it is when each line is written. A server that times work of its own
// inside the request on a clock a test drives (api's Deps.Clock, which the answers read's
// sessionanswers.Latency shares in a test) times the request's line on that clock too, so the
// line and that work read one clock; a server that writes its own lines to a logger of its own
// (api's Deps.Logger) writes its requests' lines there too.
func HandlerOn(route string, next http.Handler, clk clock.Clock, logger *slog.Logger) http.Handler {
	clk = cmp.Or[clock.Clock](clk, clock.Real())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLogged(w, r, route, auth.ForwardedAddress, next, clk, logger)
	})
}

// HandlerFunc is Handler for a handler function, which is how every Dispatch route is written.
func HandlerFunc(route string, next http.HandlerFunc) http.HandlerFunc {
	return HandlerFuncOn(route, next, nil, nil)
}

// HandlerFuncOn is HandlerOn for a handler function.
func HandlerFuncOn(route string, next http.HandlerFunc, clk clock.Clock, logger *slog.Logger) http.HandlerFunc {
	handler := HandlerOn(route, next, clk, logger)
	return handler.ServeHTTP
}

// Refused answers r with refuse, written before any route of the server read r, and logs the
// request as Handler logs a route's, so the line holds the same fields: the middleware around the
// router refuses there a request from a trusted proxy whose X-Forwarded-For that proxy could not
// have written, and no route's Handler ever sees it. Its route is RefusedRoute, and its address is
// the connection's own: the header that would name another is the one refused.
func Refused(w http.ResponseWriter, r *http.Request, refuse http.HandlerFunc) {
	serveLogged(w, r, RefusedRoute, peerAddress, refuse, clock.Real(), nil)
}

// bufferBeforeChunkingSize is the size of net/http's buffer for an answer's body, 2048 bytes
// (net/http/server.go, bufferBeforeChunkingSize, go1.27.3): an answer that ends inside it, with
// nothing flushed, is sent after the handler returns with a Content-Length of its own, and one
// that a handler flushes, or writes more than it holds, is sent chunked.
const bufferBeforeChunkingSize = 2048

// serveLogged serves r with next through a recorder the authentication layer names the caller on
// (Note), flushes what next left in the response writer's buffers before writing the line so a
// failed final write is an early end rather than a whole answer, and writes the request's line
// under route to logger once next returns or panics, with the address address reads from r and the
// time next took on clk.
//
// It flushes only an answer that is already on the wire or no longer fits net/http's buffer: one
// that a layer has flushed (recorder.FlushError), or that wrote more than bufferBeforeChunkingSize
// bytes. A flush before the handler returns makes net/http send every answer that fits the buffer
// chunked, with no Content-Length, on every route; such a small answer is left to net/http, which
// sends it with its Content-Length as it always did. Two writes still come after the line and
// cannot be read here: the one write of such a small answer, which net/http makes in
// finishRequest after the handler returns, and the 5 bytes (`0\r\n\r\n`) that end a chunked body,
// which chunkWriter.close writes there.
func serveLogged(w http.ResponseWriter, r *http.Request, route string, address func(*http.Request) string, next http.Handler, clk clock.Clock, logger *slog.Logger) {
	rec := &recorder{
		ResponseWriter: w,
		route:          route,
		kind:           KindAnonymous,
		request:        r.Context(),
		browserTiming:  wantsBrowserTiming(r, route),
		clock:          clk,
		start:          clk.Now(),
		logger:         logger,
	}
	if observer := observerOf(r.Context()); observer != nil {
		rec.observer, rec.method = observer, r.Method
	}
	completed := false
	defer func() { rec.write(r, address(r), clk.Now(), !completed) }()
	next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), callerKey{}, rec)))
	if rec.browserTiming && rec.status == 0 {
		// net/http will write an implicit 200 for a handler that returned without an answer.
		rec.startResponse(http.StatusOK)
	}
	if rec.hijacked || (!rec.flushed && rec.written <= bufferBeforeChunkingSize) {
		completed = true
		return
	}
	err := rec.FlushError()
	if err == nil || errors.Is(err, http.ErrNotSupported) || rec.closedByClient || MarkClosedByClient(rec) {
		completed = true
		return
	}
	if rec.stream.streamed {
		rec.stream.end = StreamEndWrite
	}
	panic(http.ErrAbortHandler)
}

// Note records who the server took this request's sender for. The authentication layer calls it
// wherever it resolves a caller, and the last resolution wins: a bearer is noted by what its
// token proved and then by the session it named, which is the caller a reader wants. A session
// named after a credential of its own keeps that credential as the line's `credential`:
// `token:<owner>`, `service:<subject>` (`service:<issuer name>/<subject>` beside named issuers),
// `broker-token:<writer>` or `shared-token`.
// A broker writer is a person, `service:<service>`, or a results token's
// `ci-results:<repository>/<workflow>` run session (api.brokerTokenActor).
// For the first three the session is caller-written except when the broker token proves it.
func Note(ctx context.Context, kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	switch {
	case kind == KindSession && rec.kind == KindSharedToken:
		rec.credential = KindSharedToken
	case kind == KindSession && (rec.kind == KindToken || rec.kind == KindService || rec.kind == KindBrokerToken):
		rec.credential = rec.kind + ":" + rec.id
	case kind != KindSession:
		rec.credential = ""
	}
	rec.kind, rec.id = kind, id
	rec.mu.Unlock()
}

// NoteDirectSend records the message and, when present, its settled attempt's Envoy envelope.
// Both IDs are assigned by the servers. No message content is recorded.
func NoteDirectSend(ctx context.Context, id, envelopeID string) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.mu.Lock()
		rec.messageID = id
		rec.envoyEnvelopeID = envelopeID
		rec.mu.Unlock()
	}
}

// NoteDeliveryAccept records a fresh accept's message ID. A zero storedAt omits both optional
// fields. The handler supplies only a parsed store time and a validated elapsed duration.
func NoteDeliveryAccept(ctx context.Context, id string, storedAt time.Time, elapsedMs float64) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.mu.Lock()
		rec.messageID = id
		rec.envoyStoredAt = storedAt
		rec.pluginReceiptAcceptMS = elapsedMs
		rec.mu.Unlock()
	}
}

// Caller is whom the authentication layer noted on ctx's request (Note), as the request's line
// names them: the kind and the id of the last noting, the id as it was noted, before the line's
// cut (Clip). A search's record reads it, so the record of a search and the line of its request
// name one caller. A request nothing was noted on, a context no request made and one Detached
// masks answer KindAnonymous and "", which is what the line of a request nothing was noted on
// names.
func Caller(ctx context.Context) (kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return KindAnonymous, ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.kind, rec.id
}

// RouteOf returns the request's registered route pattern, never its path or path values.
// A context with no recorder, or one Detached masks, returns an empty string.
func RouteOf(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	return rec.route
}

// MarkedClosedByClient reports whether ctx's request was marked closed by its client
// (MarkClosedByClient, which ClosedByClient calls), so its line names StatusClientClosed. A
// search's record reads it, so the record of a search and the line of its request name one
// status. A context no request made and one Detached masks answer false. Call it on the
// handler's goroutine, once the handler has written its answer, as the mark is set there.
func MarkedClosedByClient(ctx context.Context) bool {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	return rec != nil && rec.closedByClient
}

// Detached returns ctx with its request's recorder masked, so a caller resolved on it names no
// one on the line. A connection that resolves its caller again on every heartbeat
// (api.whileCallerResolves: the document socket and the live socket) does so on it: the line
// names the caller the request was admitted as, and a heartbeat that resolves only the bearer's
// credential would otherwise replace the session the request named.
func Detached(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerKey{}, (*recorder)(nil))
}

// NoteSearch records a search on its request's line: key, the keyed hash of the normalized
// request, which the line names as search_key, and shape, the statement the search chose, as
// search_shape. The search calls it when it chooses a statement, before the statement runs, so a
// search that then fails or whose client closes it still names both; a later call replaces what
// an earlier one recorded. The key is the caller's to
// make: this package writes it as it is given, so it must be one no reader can reverse.
func NoteSearch(ctx context.Context, key, shape string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchKey, rec.searchShape = key, shape
	rec.mu.Unlock()
}

// NoteFilePickerUpload records the ID and version Dispatch committed for a marked conversation
// upload from POST /api/v1/agents/{session_id}/artifacts. Its multipart body must carry exactly
// one upload_source equal to file-picker; no other upload route notes this source. The line
// names upload_source, artifact_id and artifact_version only on a signed-in person's 201.
// A keyed replay notes them only when its metadata was kept and the kept response writes without
// error (api.replayStoredAnswer). It names the original version even if a newer one now exists.
func NoteFilePickerUpload(ctx context.Context, artifactID string, version int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.uploadArtifactID, rec.uploadArtifactVersion = artifactID, version
	rec.mu.Unlock()
}

// FilePickerUpload returns the recorded artifact ID and version for a keyed response to keep.
// It returns an empty ID and zero version if the request recorded no file picker upload.
func FilePickerUpload(ctx context.Context) (artifactID string, version int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return "", 0
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.uploadArtifactID, rec.uploadArtifactVersion
}

// NoteDirectMessage records the stored message ID a direct Send on v1 or v2 answers, as
// dispatch_message_id; a keyed replay names that same message. liveView reports exactly one
// Dispatch-Message-Source header equal to live-view, never raw header text. A replay notes
// message_source only when both the original and the retry carried that marker
// (api.replayAgentMessage). The fields appear only on a signed-in person's 201.
func NoteDirectMessage(ctx context.Context, messageID string, liveView bool) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.directMessageID, rec.liveViewMessage = messageID, liveView
	rec.mu.Unlock()
}

// SearchShape returns the primary statement's shape for a diagnostic log.
func SearchShape(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.searchShape
}

// NoteSearchFallback records a second statement without replacing the primary shape.
func NoteSearchFallback(ctx context.Context, fallback string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchFallback = fallback
	rec.mu.Unlock()
}

// NoteReadShape records on its request's line the form a route that reads in more than one form
// read the request in, which the line names as read_shape: the line holds the path and never the
// query, so a reader of the log tells the forms of one path apart by it. The route calls it once it
// has parsed its query, before it reads, so a read that then fails or whose client closes it
// still names its form; a later call replaces the earlier, and a request nothing was noted on
// carries no read_shape. The shape is the caller's to build: this package writes it as it is
// given, so it must hold no text a caller typed, only what the route parsed its query into (api's
// readShape).
func NoteReadShape(ctx context.Context, shape string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.readShape = shape
	rec.mu.Unlock()
}

// CutSource is where the cut of a past-time request came from. Zero means no cut.
type CutSource uint8

const (
	// CutFromAsOf is a cut set by the query's as_of.
	CutFromAsOf CutSource = iota + 1
	// CutFromToken is a cut from the caller's read-only token.
	CutFromToken
)

func (source CutSource) word() string {
	switch source {
	case CutFromAsOf:
		return "as_of"
	case CutFromToken:
		return "token"
	default:
		return ""
	}
}

// NoteCut records where the cut came from on its request's line. The caller notes it when it
// serves the request at the cut. A context with no recorder, or one Detached masks, does nothing.
func NoteCut(ctx context.Context, source CutSource) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.cut = source
	rec.mu.Unlock()
}

// NoteAdvancesForm records on ctx's request's line the form of an issue list's advances filter, as
// advances_form, from what the listing read of it (api's parseAdvancesFilter): priorities, how many
// distinct priority ids it names, and keyword, whether it names none or any. One id alone is one,
// the list of one priority; none, any or both, with no id, are keyword; any other set, two ids or
// an id beside a keyword, is several; a filter that names nothing names no form. It takes no id, so
// the line never names the priority, and the form alone tells the list of one priority from the
// keyword reads and the unions. A listing notes it once it has read the filter, so a request it
// refuses before then names no form; a later call replaces the earlier.
func NoteAdvancesForm(ctx context.Context, priorities int, keyword bool) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	form := ""
	switch {
	case priorities == 1 && !keyword:
		form = AdvancesFormOne
	case priorities == 0 && keyword:
		form = advancesFormKeyword
	case priorities > 0:
		form = advancesFormSeveral
	}
	rec.mu.Lock()
	rec.advancesForm = form
	rec.mu.Unlock()
}

// Stream is a streamed answer's hand on its request's line, which StartStream gives the stream.
// The line names what the stream reports after the four timings, so status, elapsed_ms and bytes
// stay one run. Each moment is read on the clock the request is timed on (HandlerOn), as
// elapsed_ms is, and measured from the request's start. stream_hold_start_ms is when the stream
// took its pooled connection (Hold) and stream_hold_ms how long it held it (Release): a reader
// builds each hold's interval from the line's time less elapsed_ms, never from the line's end,
// which a gzip trailer written after the release moves. stream_fetches counts the blocks it
// fetched (Fetched). first_byte_ms is the first body byte the recorder passed on, a moment the
// recorder reads itself, named only where the stream reported that a fetch after its first
// issue's write returned a row (RowsAfterFirstWrite): an answer whose every row was read before
// its first byte is judged to its last. stream_end is the cause of an early end (End). The zero
// Stream, which a context that carries no line gets, records nothing. Call its methods on the
// handler's goroutine, where the recorder's writes are made: the line reads what they recorded
// when the handler returns.
type Stream struct{ rec *recorder }

// StartStream says that ctx's request answers with a stream, and gives the stream its hand on the
// line: a streamed answer's line names stream_fetches and the fields Stream's methods record, and
// the line of any other answer names none of them. The stream calls it before it writes, and
// writes its body through the writer's Write, whose first byte passed on is the answer's first
// byte. A context that carries no line, or one Detached masks, gets the zero Stream.
func StartStream(ctx context.Context) Stream {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec != nil {
		rec.stream.streamed = true
	}
	return Stream{rec: rec}
}

// Hold records that the stream took its pooled connection now, the start of its transaction. A
// stream that never takes one names no hold.
func (s Stream) Hold() {
	if s.rec != nil {
		s.rec.stream.holdStart = s.rec.clock.Now()
	}
}

// Release records that the stream gave its connection back now, the end of its transaction. A hold
// not released by the time the line is written is held to that time.
func (s Stream) Release() {
	if s.rec != nil {
		s.rec.stream.holdEnd = s.rec.clock.Now()
	}
}

// Fetched counts one block the stream fetched, whether or not it returned a row.
func (s Stream) Fetched() {
	if s.rec != nil {
		s.rec.stream.fetches++
	}
}

// RowsAfterFirstWrite records that a fetch after the stream's first issue's write returned a row:
// the stream wrote an issue before it read the list's last row, so its line names first_byte_ms
// wherever the recorder passed a byte on. A stream whose fetch after its first write returned no
// row, or that read every row before it wrote one, does not call it.
func (s Stream) RowsAfterFirstWrite() {
	if s.rec != nil {
		s.rec.stream.rowsAfterFirstWrite = true
	}
}

// End records why the stream ended before its last byte, StreamEndDatabase, StreamEndTimeout or
// StreamEndWrite, before it panics with http.ErrAbortHandler; a later call replaces the earlier.
// Where the request's context ended at or after the deadline the stream recorded (Deadline), the
// line names StreamEndTimeout whatever the cause, as it does for a stream that panics with no end
// recorded.
func (s Stream) End(cause string) {
	if s.rec != nil {
		s.rec.stream.end = cause
	}
}

// NoteStreamEnd records why an answer's body ended before its last byte (StreamEndDatabase,
// StreamEndTimeout or StreamEndWrite) on ctx's request's line without marking the answer as a
// streamed listing: compressAnswers calls it when a gzip trailer fails on any route, so the line
// names stream_end beside aborted=true without adding stream_fetches to a non-stream route. On a
// streamed answer, Stream.End and NoteStreamEnd write the same field, and a cancel at or after
// the stream's deadline still names StreamEndTimeout.
func NoteStreamEnd(ctx context.Context, cause string) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.stream.end = cause
	}
}

// Deadline records at, the write deadline the stream set on its connection, on the real clock as
// a connection's deadline is; a later call replaces it. net/http cancels the request's context
// when a write fails at that deadline, as it does when the client closes, so from the first call
// the recorder watches for the context's end and reads when it came: an end at or after the
// deadline is the server's timeout and not the client's close, so MarkClosedByClient reports false
// for it, and the line of a stream that ends early names stream_end=timeout beside aborted=true.
// An end before it is the client's close, as on any route.
func (s Stream) Deadline(at time.Time) {
	if s.rec == nil {
		return
	}
	stream := &s.rec.stream
	stream.deadline = at
	if stream.cancelled == nil {
		cancelled := make(chan time.Time, 1)
		stream.cancelled = cancelled
		stream.stopWatch = context.AfterFunc(s.rec.request, func() { cancelled <- time.Now() })
	}
}

// timedOut reports whether the request's context ended at or after the deadline its stream
// recorded (Stream.Deadline): the server's bound, not the client's close. A context that has ended
// has started the watch, so the read of when it ended waits only for that watch to send it, once.
func (rec *recorder) timedOut() bool {
	stream := &rec.stream
	if stream.cancelled == nil || rec.request.Err() == nil {
		return false
	}
	if stream.cancelledAt.IsZero() {
		stream.cancelledAt = <-stream.cancelled
	}
	return !stream.cancelledAt.Before(stream.deadline)
}

// NoteInboxDismissed records how many Inbox threads its request dismissed, as inbox_dismissed; 0
// is written, and a later call replaces the earlier. The line names it only on a signed-in
// person's successful request.
// Dismiss and restore requests note zero when they dismiss none. A marks request that only
// moves read marks or snoozes notes no dismissal count (api.writeMarksIn). A keyed replay notes
// none because it runs no handler.
func NoteInboxDismissed(ctx context.Context, n int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxDismissed, rec.inboxDismissedSet = n, true
	rec.mu.Unlock()
}

// InboxState is the state a replies read (GET /api/v1/me/replies) read, which its line names as
// inbox_state: one of a closed set of words, so no text of the query reaches the line. Zero means
// none.
type InboxState uint8

const (
	// InboxStateUnread is the unread threads, the read's state when it names none.
	InboxStateUnread InboxState = iota + 1
	// InboxStateInbox is every thread still in the Inbox, read or unread.
	InboxStateInbox
	// InboxStateDismissed is the threads dismissed out of the Inbox.
	InboxStateDismissed
)

func (state InboxState) word() string {
	switch state {
	case InboxStateUnread:
		return "unread"
	case InboxStateInbox:
		return "inbox"
	case InboxStateDismissed:
		return "dismissed"
	default:
		return ""
	}
}

// NoteInboxState records the state a replies read read, as inbox_state; a later call replaces
// the earlier. The line names it only on a signed-in person's successful request.
func NoteInboxState(ctx context.Context, state InboxState) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxState = state
	rec.mu.Unlock()
}

// InboxPage is the page a replies read answered, which its line names as inbox_page: one of a
// closed set of words, so no cursor or offset the query sent reaches the line. Zero means none.
type InboxPage uint8

const (
	// InboxPageFirst is a read from the top of its state: no cursor and no offset.
	InboxPageFirst InboxPage = iota + 1
	// InboxPageNext is a read past the top: a cursor, or an offset above 0.
	InboxPageNext
)

func (page InboxPage) word() string {
	switch page {
	case InboxPageFirst:
		return "first"
	case InboxPageNext:
		return "next"
	default:
		return ""
	}
}

// NoteInboxPage records the page a replies read answered, as inbox_page; a later call replaces
// the earlier. The line names it only on a signed-in person's successful request.
func NoteInboxPage(ctx context.Context, page InboxPage) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxPage = page
	rec.mu.Unlock()
}

// NoteInboxGated records how many rows an Inbox read answered with an approval gate, as
// inbox_gated; 0 is written, and a later call replaces the earlier. The line names it only on a
// signed-in person's successful request.
// GET /api/v1/inbox and GET /api/v1/me/replies note it; GET /api/v2/me/threads does not.
func NoteInboxGated(ctx context.Context, n int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxGated, rec.inboxGatedSet = n, true
	rec.mu.Unlock()
}

// NoteInboxQuoted records how many rows an Inbox read answered that are comments anchored to
// document text, as inbox_quoted; 0 is written, and a later call replaces the earlier. The line
// names it only on a signed-in person's successful request.
func NoteInboxQuoted(ctx context.Context, n int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxQuoted, rec.inboxQuotedSet = n, true
	rec.mu.Unlock()
}

// Part is a writer that records one part of a request's answer apart from the request's own
// writer, on a goroutine of its own: a member of a read of several records (api's readAnswer). It
// names the writer of the request it is a part of (PartOf), whose client's close it reads and whose
// logger its lines go to, and a lookup through it marks nothing, since a part runs beside other
// parts and the request's handler marks the request itself once every part is done.
type Part interface {
	PartOf() http.ResponseWriter
}

// closedRecorder is the recorder of the request w answers where that request's client closed it,
// as MarkClosedByClient reads it, and nil where it did not. It marks nothing, so it may be called
// on any goroutine: it follows each layer's Unwrap to the request's recorder and reads the
// request's own context. A writer this package did not wrap, or one that hides what it wraps,
// answers nil.
func closedRecorder(w http.ResponseWriter) *recorder {
	for {
		switch layer := w.(type) {
		case *recorder:
			if !errors.Is(layer.request.Err(), context.Canceled) {
				return nil
			}
			return layer
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return nil
		}
	}
}

// MarkClosedByClient reports whether the client of the request that w answers closed it before
// its answer, and when it did, gives the request's line StatusClientClosed in place of the status
// the request is answered with, whether that status was written before the close or after it.
// It changes nothing the client is sent. It reads the request's own context, which only the client
// and a deadline set on its connection end while the handler runs. net/http cancels it when the
// connection fails a read or a write: the client closed the connection, half-closed its side (a
// read that meets the end of the stream), or reset the stream, or a deadline set on the connection
// ran out. A client that gives up waiting - a page at its own deadline, a proxy at its timeout -
// closes the same way, so a 499 says the client left, and its line's elapsed_ms says how long it
// waited. One Dispatch route leaves a deadline set on its connection while its handler works: api's
// streamed issue listing (GET /api/v1/issues), whose bound is its connection's write deadline and
// which records that deadline on its line (Stream.Deadline). A cancel at or after it is the
// server's timeout: MarkClosedByClient reports false, and the stream's line, of an early end,
// reads stream_end=timeout and aborted=true, a fault and never a 499; only a cancel before it is
// the client's close. No other route leaves a deadline set on its connection past the end of the
// body while its handler works (api's readFor), and Dispatch shuts down without closing a
// connection under a request (cmd/dispatch's shutdown). A cancel that Dispatch makes - a handler's
// own context, the server's lifetime - leaves it live. w is the writer a handler was given: the
// walk follows each layer's Unwrap, as http.ResponseController does. A Part answers for the
// request it is a part of and marks nothing: the request's own handler marks it, on its goroutine,
// once its parts are done. A writer this package did not wrap, or one that hides what it wraps
// (api.keyedAnswer, whose answer a key keeps), reports false. A route that ends the body it has
// begun when its client closes (api's streamed issue listing) panics with http.ErrAbortHandler
// after it marks the request closed, so net/http drops the connection and a client that only
// half-closed does not read the cut body as whole; the line of a marked request reads 499 and
// never aborted.
func MarkClosedByClient(w http.ResponseWriter) bool {
	return markClosedByClient(w) != nil
}

// markClosedByClient is MarkClosedByClient answering the recorder of the request whose client
// closed it, nil where it did not: the recorder it marked, or for a Part, its request's recorder
// unmarked (closedRecorder), whose logger alone a caller reads, since that request's handler marks
// it.
func markClosedByClient(w http.ResponseWriter) *recorder {
	for {
		switch layer := w.(type) {
		case *recorder:
			if !errors.Is(layer.request.Err(), context.Canceled) || layer.timedOut() {
				return nil
			}
			layer.closedByClient = true
			return layer
		case Part:
			return closedRecorder(layer.PartOf())
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return nil
		}
	}
}

// closedByClientMessage is the one debug line ClosedByClient writes for a request its client
// closed.
const closedByClientMessage = "dispatch: request closed by its client"

// ClosedByClient reports whether err failed the request w answers because the request's own
// client closed it before the answer (a page that navigated away, a closed tab, a search the bar
// replaced): err is context.Canceled and the client ended the request (MarkClosedByClient). When
// it did, the request's line says StatusClientClosed and one debug line stands in for the warning
// or error line a failure writes, written to the logger the request's line goes to (HandlerOn);
// for a Part, the line and the logger are its request's, and that request's handler marks the
// line. The caller still answers the request as it answers any other failure, so a client that
// only half-closed its side and still reads gets the error rather than an empty 200 that would
// read as success (net/http ends the request's context on that half-close too). Any other failure
// that reaches a request its client also ended, as a dependency's answer can land together with
// the close, is that failure and reports false; so does a cancel the client did not cause - a
// handler's own context, the server's lifetime - which leaves the request's context live, a cancel
// at or after the deadline a stream recorded (Stream.Deadline), which is the server's timeout, and
// a writer that hides the request's (api.keyedAnswer). The debug line carries no part of err: its
// chain carries whatever the request wrapped it in, the caller's own identity among it, and the
// request line already names the route and the caller (CodeQL go/clear-text-logging).
func ClosedByClient(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, context.Canceled) {
		return false
	}
	rec := markClosedByClient(w)
	if rec == nil {
		return false
	}
	rec.log().Debug(closedByClientMessage)
	return true
}

// Member writes the line of one member of a read of several single reads (api's
// listReferenceReads) whose single read answered a server fault (5xx), beside the line of the
// request it is a member of, which reads 200: the route and status that single read's own line
// would read had it been sent alone, so a reader of the log's statuses still sees the fault. r is
// that request, whose line names it as member_of and whose caller, host, address, peer and user
// agent the member's line repeats. route is the single read's registered pattern and path its
// escaped path, with no query; written is the member's answer in bytes, and elapsed its own time.
// The member's store time and its requests to GitHub stay on the request's line, which counted
// them, so this line carries none.
// A member that answered below 500 writes no line, and nor does a member of a request its client
// closed, whose own line reads StatusClientClosed for them all. The line goes to the logger the
// request's line goes to (HandlerOn).
func Member(r *http.Request, route, path string, status int, elapsed time.Duration, written int) {
	if status < http.StatusInternalServerError {
		return
	}
	kind, id, credential, enclosing := KindAnonymous, "", "", ""
	logger := slog.Default()
	if rec, _ := r.Context().Value(callerKey{}).(*recorder); rec != nil {
		if errors.Is(rec.request.Err(), context.Canceled) {
			return
		}
		rec.mu.Lock()
		kind, id, credential = rec.kind, rec.id, rec.credential
		rec.mu.Unlock()
		enclosing = rec.route
		logger = rec.log()
	}
	attrs := []any{
		fieldMethod, http.MethodGet,
		fieldRoute, route,
		fieldPath, Clip(path),
		fieldCallerKind, kind,
		fieldCaller, Clip(id),
		fieldHost, Clip(r.Host),
		fieldAddress, Clip(auth.ForwardedAddress(r)),
		fieldPeer, peerAddress(r),
		fieldUserAgent, Clip(r.UserAgent()),
		fieldStatus, status,
		fieldElapsedMS, elapsed.Milliseconds(),
		fieldBytesWritten, written,
		fieldMemberOf, enclosing,
	}
	if credential != "" {
		attrs = append(attrs, fieldCredential, credential)
	}
	logger.Info(Message, attrs...)
}

// Field names in the order write emits them.
const (
	// fieldMethod is the request's HTTP method.
	fieldMethod = "method"

	// fieldRoute is the route pattern (for example, /api/v1/issues/{key}), grouping requests
	// regardless of the IDs in their paths. "unmatched" covers paths the router reserves for
	// the server that no route serves. /auth/start and /auth/callback keep their patterns when
	// they answer a former host with a 404. [RefusedRoute] covers FORWARDED_FOR_INVALID:
	// the line has the usual fields, with an anonymous caller and the peer's address.
	fieldRoute = "route"

	// fieldPath is the request's escaped path (a%2Fb stays a%2Fb), without the query string.
	fieldPath = "path"

	// fieldCallerKind is how authentication resolved the caller. The Kind constants distinguish
	// a signed-in user, a session a bearer named in its actor or a broker token proved, a
	// personal agent token, a service-account token, a broker token, the shared agent token,
	// and an anonymous request (public, unauthenticated, refused or unmatched).
	fieldCallerKind = "caller_kind"

	// fieldCaller is the caller's identity: a person's lowercase email, the session ID, the
	// personal token's owner, the service account's subject (`<issuer name>/<subject>` where the
	// issuers are named, KindService) or the identity the broker token names (KindBrokerToken).
	// Shared-token and anonymous callers name nobody.
	fieldCaller = "caller"

	// fieldHost is the Host the client wrote, with its case and port, not a forwarded header.
	// It shows which canonical, served or former address a caller still uses, including the
	// address a Google sign-in callback came back to beside the person it signed in. Move an
	// address to DISPATCH_FORMER_ORIGINS, then remove it, only once its callers no longer need it.
	fieldHost = "host"

	// fieldAddress is the caller's address as auth.ForwardedAddress reads it. The router
	// resolves it once under DISPATCH_TRUSTED_PROXY_RANGES. From a trusted proxy it is the
	// second-to-last entry in the one X-Forwarded-For line (before the forwarding rule's
	// address), grouped by /64 for IPv6; entries to its left are not used. A refused header
	// leaves the peer's address. From any other peer it is the rightmost entry, or the peer's
	// address if there is none.
	fieldAddress = "address"

	// fieldPeer is the connection's own address without its port: unlike a forwarded address
	// on a direct connection, it cannot be set by an HTTP header.
	fieldPeer = "peer"

	// fieldUserAgent is User-Agent. With the caller's address it distinguishes callers that
	// share a credential.
	fieldUserAgent = "user_agent"

	// fieldStatus is the response status. A panic before a status was written logs 500 even
	// though net/http closes the connection or resets the stream without sending a status.
	// A failure caused by the client closing the request logs [StatusClientClosed] instead
	// and is not logged as a server fault; a half-closed client can still read the error.
	// This can be a page navigating away, a page or proxy timing out, or a client leaving during
	// a commit whose outcome is unknown. Compare fieldElapsedMS with the dashboard's
	// REQUEST_DEADLINE_MS to tell a slow request from a caller that moved on. A cancellation by
	// Dispatch is not a client close: api's writeHandlerError (handler_errors.go) decides its
	// status and log line. A keyed write runs independently of the client and keeps the status it
	// answered.
	fieldStatus = "status"

	// fieldElapsedMS is the request's duration in milliseconds, up to the connection ending
	// for a websocket.
	fieldElapsedMS = "elapsed_ms"

	// fieldBytesWritten is the number of response body bytes written. A websocket upgrade
	// logs switching protocols and no bytes; the socket writes its frames after hijacking.
	fieldBytesWritten = "bytes"

	// fieldDatabaseMS is the sum in milliseconds of statements sent on the request's context
	// (store.requestTimer). A query includes reading and scanning until its rows close and a
	// batch runs through closing its results. Concurrent statements can add up to more than
	// the request's duration. The roster's listener fetch and store write, background work
	// such as broadcast delivery, answer runs and display-tree storage (api.detachedFrom),
	// and websocket heartbeat checks use other contexts and add nothing.
	fieldDatabaseMS = "db_ms"

	// fieldDatabaseCalls counts the statements timed for db_ms: each single statement
	// including begin and commit, each query in a batch and each copy. A pgx prepare done
	// for a statement is part of that statement's time, not another call.
	fieldDatabaseCalls = "db_calls"

	// fieldDatabaseWaitMS sums the milliseconds each pool acquire took, including opening
	// a connection and time spent on failed acquires. It is not included in db_ms.
	fieldDatabaseWaitMS = "db_wait_ms"

	// fieldRosterWaitMS is the time in milliseconds spent reading the listener's session
	// list (api.readRouteRoster) for route status and agents lists: the time to read the
	// shared copy and any wait for a refresh when it is missing or expired (api.routeRosterTTL).
	// The statement reading the shared copy also counts in db_ms and db_calls. A request
	// that does not read a roster, such as an issue list that needs no route or claim state,
	// records zero.
	fieldRosterWaitMS = "roster_wait_ms"

	// fieldGitHubCalls counts the requests the request sent to GitHub on its own context, through
	// GitHubTransport, which says what counts as one: the App's REST and GraphQL calls, its
	// installation lookups and token mints, the web app's GitHub reads (/api/github/rest/), and the
	// account link's code exchange, refresh, /user read and revocation (githubapp's buildREST and
	// githuboauth.New wrap it). A redirect the client follows is two requests. A request that sent
	// none records zero.
	fieldGitHubCalls = "github_calls"

	// fieldReadShape is the form NoteReadShape recorded for a route that reads in more than one
	// form, so the line tells the forms of one path apart without its query. api.readShape in
	// internal/dispatch/api/read_shape.go owns its members and their spelling, built from the
	// parsed query and never from its text. A request with no shape noted omits it.
	fieldReadShape = "read_shape"

	// fieldCredential appears only when a session was noted with a credential, in the forms
	// documented by Note. The broker token proves its session; other session IDs are caller-written.
	fieldCredential = "credential"

	// fieldMessageID is the server-assigned message ID noted by NoteDirectSend or NoteDeliveryAccept.
	fieldMessageID = "message_id"

	// fieldEnvoyEnvelopeID is the settled attempt's server-assigned envelope ID, when NoteDirectSend has one.
	fieldEnvoyEnvelopeID = "envoy_envelope_id"

	// fieldEnvoyStoredAt is the parsed store time noted by NoteDeliveryAccept, omitted when zero.
	fieldEnvoyStoredAt = "envoy_stored_at"

	// fieldPluginReceiptToAcceptMS is NoteDeliveryAccept's validated elapsed duration in milliseconds,
	// emitted only with fieldEnvoyStoredAt.
	fieldPluginReceiptToAcceptMS = "plugin_receipt_to_accept_ms"

	// fieldSearchKey counts repeated route searches without query text.
	// api.searchRequestKey in internal/dispatch/api/search.go owns its hash inputs and encoding.
	fieldSearchKey = "search_key"

	// fieldSearchShape names the result statement chosen; api.searchShape* in
	// internal/dispatch/api/search.go owns the values. "meaning-every" searches all projects,
	// "meaning-scoped" searches selected projects after the project fill, and "meaning-joined"
	// uses joins for filters or before the fill.
	// "keyword" also covers a present-time search restricted to comments or documents on an
	// embedder-enabled server while every meaning slot is held; with a slot free, such a search
	// runs the meaning statement and names one of the "meaning-*" shapes.
	fieldSearchShape = "search_shape"

	// fieldSearchFallback names a keyword read beside or after the meaning statement without
	// replacing its shape. api.searchFallback* in internal/dispatch/api/search.go owns its values.
	fieldSearchFallback = "search_fallback"

	// fieldCut records only the source of a past-time read, never its timestamp. A read-only
	// token's cut ("token") wins over a query cut ("as_of"). Present-time reads (including
	// GET /api/v1/whoami and GET /api/v2/me with a cut token) and requests refused before
	// serving a cut omit the field.
	fieldCut = "cut"

	// fieldWebBuild is a dashboard page's entry chunk (contracts.DashboardEntryChunkPattern)
	// or its Vite build ID. Dashboard reads, writes, uploads and build checks send it in
	// contracts.DispatchWebBuildHeader. The live socket can send contracts.LiveSocketWebBuildParam
	// instead because browsers cannot set the header on a websocket; the header wins and no
	// other route reads that query parameter. This field grants no authority. Without a build
	// name, as with agents, the CLI or older dashboard pages, it is omitted.
	fieldWebBuild = "web_build"

	// fieldQueryKeys names the request's query keys alone, each once and sorted, never a value
	// (queryKeys). A request with no query omits it.
	fieldQueryKeys = "query_keys"

	// fieldAdvancesForm is the form of an issue list's advances filter (NoteAdvancesForm), never
	// the priority it names. A request that noted none omits it.
	fieldAdvancesForm = "advances_form"

	// fieldStreamHoldStartMS and fieldStreamHoldMS are when a streamed answer took its pooled
	// connection and how long it held it (Stream.Hold, Stream.Release), on a stream that took one.
	fieldStreamHoldStartMS = "stream_hold_start_ms"
	fieldStreamHoldMS      = "stream_hold_ms"

	// fieldStreamFetches counts the blocks a streamed answer fetched (Stream.Fetched). Every
	// streamed answer's line carries it.
	fieldStreamFetches = "stream_fetches"

	// fieldFirstByteMS is when the recorder passed on the first body byte of a stream that wrote
	// an issue before it read the list's last row (Stream.RowsAfterFirstWrite).
	fieldFirstByteMS = "first_byte_ms"

	// fieldStreamEnd is the cause of an answer's early end (Stream.End), timeout on a stream whose
	// request's context ended at or after its deadline.
	fieldStreamEnd = "stream_end"

	// fieldRequestID is the timing ID sent in contracts.DispatchTimingIDHeader for an eligible
	// person's response (startResponse). Aborted, closed or cancelled requests omit it.
	fieldRequestID = "request_id"

	// fieldUploadSource marks the file-picker upload NoteFilePickerUpload recorded, only on a
	// signed-in person's 201. NoteFilePickerUpload also defines when a keyed replay notes it.
	fieldUploadSource = "upload_source"

	// fieldArtifactID is the committed upload's artifact ID recorded by NoteFilePickerUpload.
	fieldArtifactID = "artifact_id"

	// fieldArtifactVersion is the committed upload's original version recorded by NoteFilePickerUpload,
	// even when a newer version exists.
	fieldArtifactVersion = "artifact_version"

	// fieldDispatchMessageID is the stored message ID NoteDirectMessage recorded for a direct Send
	// on v1 or v2, including a keyed replay, only on a signed-in person's 201.
	fieldDispatchMessageID = "dispatch_message_id"

	// fieldMessageSource is the live-view marker NoteDirectMessage recorded, never raw header text.
	// A replay notes it only when both the original and retry carried that marker.
	fieldMessageSource = "message_source"

	// fieldInboxDismissed is the number of threads NoteInboxDismissed recorded as dismissed,
	// including zero, only on a signed-in person's successful request.
	fieldInboxDismissed = "inbox_dismissed"

	// fieldInboxState is the replies read's state recorded by NoteInboxState, only on a
	// signed-in person's successful request.
	fieldInboxState = "inbox_state"

	// fieldInboxPage is the replies read's page recorded by NoteInboxPage, without a cursor or
	// offset, only on a signed-in person's successful request.
	fieldInboxPage = "inbox_page"

	// fieldInboxGated is the number of rows NoteInboxGated recorded with an approval gate,
	// including zero, only on a signed-in person's successful request.
	fieldInboxGated = "inbox_gated"

	// fieldInboxQuoted is the number of rows NoteInboxQuoted recorded as comments anchored to
	// document text, including zero, only on a signed-in person's successful request.
	fieldInboxQuoted = "inbox_quoted"

	// fieldAborted is true only when the handler panics, as an artifact download does if
	// streaming from its store fails after it starts the response, and the client did not close
	// the request (MarkClosedByClient). The line is still written and the panic still reaches
	// net/http.
	fieldAborted = "aborted"

	fieldContinuation = "continuation"

	// fieldRequestStartedAt is the real wall-clock start, only on requests stamped at the root.
	fieldRequestStartedAt = "request_started_at"

	// fieldMemberOf is on a member's line alone (Member): the route of the read of several whose
	// member answered a server fault, which write never emits.
	fieldMemberOf = "member_of"
)

// write logs the request's line at end on the request's clock, and observes a reply not observed
// at its first byte (Observer): at the end of its last write, or at end for a handler that wrote
// nothing. A handler that panicked is observed as a 5xx whatever status it wrote, unless its
// request was marked closed by its client (MarkClosedByClient), whose line reads 499 and carries
// no aborted.
func (rec *recorder) write(r *http.Request, address string, end time.Time, aborted bool) {
	rec.mu.Lock()
	kind, id, credential := rec.kind, rec.id, rec.credential
	searchKey, searchShape, searchFallback, readShape := rec.searchKey, rec.searchShape, rec.searchFallback, rec.readShape
	advancesForm := rec.advancesForm
	messageID := rec.messageID
	envelopeID, storedAt, elapsedMs := rec.envoyEnvelopeID, rec.envoyStoredAt, rec.pluginReceiptAcceptMS
	uploadArtifactID, uploadArtifactVersion := rec.uploadArtifactID, rec.uploadArtifactVersion
	directMessageID, liveViewMessage := rec.directMessageID, rec.liveViewMessage
	cut := rec.cut
	inboxDismissed, inboxDismissedSet := rec.inboxDismissed, rec.inboxDismissedSet
	inboxState, inboxPage := rec.inboxState, rec.inboxPage
	inboxGated, inboxGatedSet := rec.inboxGated, rec.inboxGatedSet
	inboxQuoted, inboxQuotedSet := rec.inboxQuoted, rec.inboxQuotedSet
	rec.mu.Unlock()
	status := rec.status
	switch {
	case rec.closedByClient:
		status = StatusClientClosed
	case status == 0:
		// A handler that wrote nothing answered 200 with an empty body. One that panicked is
		// logged as 500, though net/http writes no status: it closes the connection (HTTP/1)
		// or resets the stream (HTTP/2).
		status = http.StatusOK
		if aborted {
			status = http.StatusInternalServerError
		}
	}
	if rec.observer != nil && !rec.observed {
		observedEnd, observed := cmp.Or(rec.lastWrite, end), status
		if aborted && !rec.closedByClient {
			observed = http.StatusInternalServerError
		}
		rec.observer.observe(rec.method, rec.route, observed, observedEnd.Sub(rec.start))
	}
	// Keep the fixed fields in the declaration order above, before every optional field;
	// read_shape is the first optional field.
	attrs := []any{
		fieldMethod, Clip(r.Method),
		fieldRoute, rec.route,
		fieldPath, Clip(r.URL.EscapedPath()),
		fieldCallerKind, kind,
		fieldCaller, Clip(id),
		fieldHost, Clip(r.Host),
		fieldAddress, Clip(address),
		fieldPeer, peerAddress(r),
		fieldUserAgent, Clip(r.UserAgent()),
		fieldStatus, status,
		fieldElapsedMS, end.Sub(rec.start).Milliseconds(),
		fieldBytesWritten, rec.written,
		fieldDatabaseMS, time.Duration(rec.timing.database.Load()).Milliseconds(),
		fieldDatabaseCalls, rec.timing.statements.Load(),
		fieldDatabaseWaitMS, time.Duration(rec.timing.poolWait.Load()).Milliseconds(),
		fieldRosterWaitMS, time.Duration(rec.timing.rosterWait.Load()).Milliseconds(),
		fieldGitHubCalls, rec.timing.githubCalls.Load(),
	}
	if readShape != "" {
		attrs = append(attrs, fieldReadShape, readShape)
	}
	if credential != "" {
		attrs = append(attrs, fieldCredential, credential)
	}
	if messageID != "" {
		attrs = append(attrs, fieldMessageID, messageID)
	}
	if envelopeID != "" {
		attrs = append(attrs, fieldEnvoyEnvelopeID, envelopeID)
	}
	if !storedAt.IsZero() {
		attrs = append(attrs, fieldEnvoyStoredAt, storedAt.Format(time.RFC3339Nano), fieldPluginReceiptToAcceptMS, elapsedMs)
	}
	if searchKey != "" {
		attrs = append(attrs, fieldSearchKey, searchKey)
	}
	if searchShape != "" {
		attrs = append(attrs, fieldSearchShape, searchShape)
	}
	if searchFallback != "" {
		attrs = append(attrs, fieldSearchFallback, searchFallback)
	}
	if word := cut.word(); word != "" {
		attrs = append(attrs, fieldCut, word)
	}
	if build := pageBuild(rec.route, r); build != "" {
		attrs = append(attrs, fieldWebBuild, Clip(build))
	}
	// The query is parsed once, for its keys and for the page of a continued list.
	var query url.Values
	if r.URL.RawQuery != "" {
		query = r.URL.Query()
	}
	if keys := queryKeys(query); keys != "" {
		attrs = append(attrs, fieldQueryKeys, keys)
	}
	if advancesForm != "" {
		attrs = append(attrs, fieldAdvancesForm, advancesForm)
	}
	if rec.stream.streamed {
		attrs = rec.streamAttrs(attrs, end, aborted)
	} else if rec.stream.end != "" {
		attrs = append(attrs, fieldStreamEnd, rec.stream.end)
	}
	if rec.browserTimingID != "" && kind == KindUser && !aborted && !rec.closedByClient && rec.request.Err() == nil {
		attrs = append(attrs, fieldRequestID, rec.browserTimingID)
	}
	if kind == KindUser && status == http.StatusCreated && !aborted {
		if uploadArtifactID != "" {
			attrs = append(attrs, fieldUploadSource, contracts.DispatchFilePickerUploadSource, fieldArtifactID, uploadArtifactID, fieldArtifactVersion, uploadArtifactVersion)
		}
		if directMessageID != "" {
			attrs = append(attrs, fieldDispatchMessageID, directMessageID)
			if liveViewMessage {
				attrs = append(attrs, fieldMessageSource, contracts.DispatchLiveViewMessageSource)
			}
		}
	}
	// The Inbox fields appear only on a signed-in person's successful request. A refused,
	// failed, aborted or closed request (499) names none of what its handler noted.
	if kind == KindUser && status >= http.StatusOK && status < http.StatusMultipleChoices && !aborted {
		if inboxDismissedSet {
			attrs = append(attrs, fieldInboxDismissed, inboxDismissed)
		}
		if word := inboxState.word(); word != "" {
			attrs = append(attrs, fieldInboxState, word)
		}
		if word := inboxPage.word(); word != "" {
			attrs = append(attrs, fieldInboxPage, word)
		}
		if inboxGatedSet {
			attrs = append(attrs, fieldInboxGated, inboxGated)
		}
		if inboxQuotedSet {
			attrs = append(attrs, fieldInboxQuoted, inboxQuoted)
		}
	}
	if aborted && !rec.closedByClient {
		attrs = append(attrs, fieldAborted, true)
	}
	if page := continuationPage(rec.route, query); page != "" {
		attrs = append(attrs, fieldContinuation, page)
	}
	if wallStart, ok := r.Context().Value(requestStartKey{}).(time.Time); ok {
		// Format explicitly: slog's text handler truncates time-valued attributes to milliseconds.
		attrs = append(attrs, fieldRequestStartedAt, wallStart.UTC().Format(time.RFC3339Nano))
	}
	if rec.stream.stopWatch != nil {
		rec.stream.stopWatch()
	}
	rec.log().Info(Message, attrs...)
}

// streamAttrs is attrs with the fields of a streamed answer's line (Stream) after them, for a line
// written at end, aborted where its handler panicked: the hold where the stream took a connection,
// the fetches, the first byte where the stream reported rows after its first write and the
// recorder passed a byte on, and the cause of an early end, timeout where the request's context
// ended at or after the stream's deadline.
func (rec *recorder) streamAttrs(attrs []any, end time.Time, aborted bool) []any {
	stream := &rec.stream
	if !stream.holdStart.IsZero() {
		released := stream.holdEnd
		if released.IsZero() {
			released = end
		}
		attrs = append(attrs,
			fieldStreamHoldStartMS, stream.holdStart.Sub(rec.start).Milliseconds(),
			fieldStreamHoldMS, released.Sub(stream.holdStart).Milliseconds())
	}
	attrs = append(attrs, fieldStreamFetches, stream.fetches)
	if stream.rowsAfterFirstWrite && !stream.firstByte.IsZero() {
		attrs = append(attrs, fieldFirstByteMS, stream.firstByte.Sub(rec.start).Milliseconds())
	}
	cause := stream.end
	if (aborted || cause != "") && rec.timedOut() {
		cause = StreamEndTimeout
	}
	if cause != "" {
		attrs = append(attrs, fieldStreamEnd, cause)
	}
	return attrs
}

// queryKeys is the query_keys of a request whose query is query, as the server reads it
// (url.URL.Query: unescaped, a key sent with no value among them): the distinct names of its keys,
// sorted and comma-joined, never a value, and clipped as every caller-written field is; "" for a
// request with no query.
func queryKeys(query url.Values) string {
	if len(query) == 0 {
		return ""
	}
	return Clip(strings.Join(slices.Sorted(maps.Keys(query)), ","))
}

// continuationPage is the continuation field of a request to route whose query is query, as the
// server reads it (url.URL.Query, which queryKeys reads too): ContinuationLater on a request to one
// of the two issue lists of /api/v2 whose query holds page_token, whatever its value and whatever
// else the query holds, ContinuationFirst on one whose query holds no page_token and
// continuation=true, and "" on every other request. It reads the query itself rather than what a
// handler noted, so a request the decoder refused before any handler ran names its page too, and
// it names a key's presence and continuation's value alone, never the value of page_token.
func continuationPage(route string, query url.Values) string {
	if route != issueListRoute && route != projectIssueListRoute {
		return ""
	}
	switch {
	case query.Has("page_token"):
		return ContinuationLater
	case slices.Contains(query["continuation"], "true"):
		return ContinuationFirst
	}
	return ""
}

// wantsBrowserTiming accepts only the fixed opt-in on the routes the dashboard can time.
// No caller-supplied value becomes part of the ID.
func wantsBrowserTiming(r *http.Request, route string) bool {
	values := r.Header.Values(contracts.DispatchTimingHeader)
	if len(values) != 1 || values[0] != "1" {
		return false
	}
	return contracts.AllowsDispatchTiming(r.Method, route)
}

// peerAddress is the connection's own address without its port: the hop that reached Dispatch,
// which a caller cannot forge as it can an X-Forwarded-For header on a direct path.
func peerAddress(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return Clip(r.RemoteAddr)
}

// pageBuild is the build a dashboard page names on r, served under route: its request header, else,
// on the live socket's route alone (LiveSocketRoute), the query parameter its upgrade names it in.
// A request that names neither, an agent's or a CLI's among them, names none, and no other route's
// query is parsed for it.
func pageBuild(route string, r *http.Request) string {
	if build := r.Header.Get(contracts.DispatchWebBuildHeader); build != "" || route != LiveSocketRoute {
		return build
	}
	return r.URL.Query().Get(contracts.LiveSocketWebBuildParam)
}

// Clip cuts caller-written text to fieldBytes, dropping a rune the cut splits. It is the line's
// cut of every field a caller wrote, exported so a store that keeps such text beside the line (a
// search's record: its caller id and its client) keeps what the line names: byte for byte for text
// a database column can store, and with each run of bytes that are not UTF-8, and each U+0000,
// replaced before the cut (searchorigin).
func Clip(text string) string {
	if len(text) <= fieldBytes {
		return text
	}
	return strings.ToValidUTF8(text[:fieldBytes], "")
}

package accesslog

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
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

// callerKey carries the request's recorder, which the authentication layer names the caller on.
// A nil *recorder under it masks the request's recorder (Detached).
type callerKey struct{}

// recorder is one request's response writer and its line's facts. It wraps the server's writer
// rather than replacing it, and carries through the three interfaces Dispatch's handlers take it
// for: Flusher for the body drain's flush of an answer (api.drainingWriter), Hijacker for the
// websocket upgrade, and ReaderFrom so an artifact download still streams through the server's own
// copy.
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
	logID                 string
	messageID             string
	envoyEnvelopeID       string
	envoyStoredAt         time.Time
	pluginReceiptAcceptMS float64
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
	// cut is where the request's cut came from (NoteCut).
	cut CutSource
	// timing is what the request spent waiting on others (TimingOf), added from any goroutine.
	timing Timing
	// readShape is the form a route that reads in more than one form read the request in
	// (NoteReadShape).
	readShape string
	// observer times the request into RequestDurationMetric (WithObserver), nil when nothing does,
	// and clock, start and method are what it reads beside route, set only beside it. streaming
	// says whether the response streams (streams), set with status once its status and headers are
	// fixed (startResponse). lastWrite is when the reply's last write ended, and observed that the
	// request has been observed, at a streaming response's first byte. source is what ReadFrom
	// hands the server's copy of a streaming response, so it observes at its source's first byte
	// (sourceRead). All of them are the handler's goroutine's, as status is, and none is touched
	// while observer is nil.
	observer  *Observer
	clock     clock.Clock
	start     time.Time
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
// detachedFrom, each on a context that masks the request's line), and a websocket's credential
// checks of its caller, once a second (api's whileCallerResolves, api.Deps.CredentialCheck). Each
// add is atomic: statements a request runs side by side each add their own time, so db_ms can
// pass elapsed_ms.
// The time is the real clock's, whatever clock elapsed_ms is read on (HandlerOn), and each sum
// is kept in nanoseconds and cut to milliseconds once, when the line is written.
// A query's time runs from its send until its rows are closed, so it includes reading and
// scanning them, and a batch's until its results are closed. A transaction's begin and its
// commit each count as a statement, as does each query of a batch and each copy. A statement
// that pgx prepares first counts once, and the prepare's time is part of that statement's time.
// A wait for a pooled connection includes the time to open a new connection, and a wait that
// failed still counts.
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

type gitHubCallsKey struct{}

// CountGitHubCalls counts the requests a background operation sends through GitHubTransport.
// A shared fetch's requests belong to the operation that started it, not to its waiters.
func CountGitHubCalls(ctx context.Context) (context.Context, *atomic.Int64) {
	count := new(atomic.Int64)
	return context.WithValue(ctx, gitHubCallsKey{}, count), count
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
	var count *atomic.Int64
	if timing := TimingOf(ctx); timing != nil {
		count = &timing.githubCalls
	} else {
		count, _ = ctx.Value(gitHubCallsKey{}).(*atomic.Int64)
	}
	if count != nil && githubrate.Counted(ctx) {
		count.Add(1)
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

func (rec *recorder) Write(body []byte) (int, error) {
	if rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	rec.sending()
	written, err := rec.ResponseWriter.Write(body)
	rec.written += int64(written)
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

func (rec *recorder) Flush() {
	if flusher, ok := rec.ResponseWriter.(http.Flusher); ok {
		if rec.status == 0 {
			rec.startResponse(http.StatusOK)
		}
		rec.sending()
		flusher.Flush()
		rec.sent()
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
	if err == nil && rec.status == 0 {
		rec.status = http.StatusSwitchingProtocols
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
// passes on to net/http. The time the line records is read on the real clock, and the line goes
// to the default logger as it is when the line is written (HandlerOn). The line's address is the
// caller's as Dispatch keys it (auth.ForwardedAddress).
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

// serveLogged serves r with next through a recorder the authentication layer names the caller on
// (Note), and writes the request's line under route to logger once next returns or panics, with
// the address address reads from r and the time next took on clk.
func serveLogged(w http.ResponseWriter, r *http.Request, route string, address func(*http.Request) string, next http.Handler, clk clock.Clock, logger *slog.Logger) {
	start := clk.Now()
	rec := &recorder{
		ResponseWriter: w,
		route:          route,
		kind:           KindAnonymous,
		request:        r.Context(),
		browserTiming:  wantsBrowserTiming(r, route),
		logger:         logger,
	}
	if observer := observerOf(r.Context()); observer != nil {
		rec.observer, rec.clock, rec.start, rec.method = observer, clk, start, r.Method
	}
	completed := false
	defer func() {
		returned := clk.Now()
		rec.write(r, address(r), returned.Sub(start), returned, !completed)
	}()
	next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), callerKey{}, rec)))
	if rec.browserTiming && rec.status == 0 {
		// net/http will write an implicit 200 for a handler that returned without an answer.
		rec.startResponse(http.StatusOK)
	}
	completed = true
}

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

// LogID names the request on internal diagnostic lines. It is assigned only when the
// request needs it, and is shared by its concurrent reads.
func LogID(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.logID == "" {
		rec.logID = uuid.NewString()
	}
	return rec.logID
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
// one on the line. A connection that resolves its caller again on its credential check
// (api.whileCallerResolves: the document socket and the live socket, every api.Deps.CredentialCheck)
// does so on it: the line names the caller the request was admitted as, and a check that resolves
// only the bearer's credential would otherwise replace the session the request named.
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
// ends while the handler runs. net/http cancels it when the connection fails a read or a write:
// the client closed the connection, half-closed its side (a read that meets the end of the
// stream), or reset the stream, or a deadline set on the connection ran out. A client that gives
// up waiting - a page at its own deadline, a proxy at its timeout - closes the same way, so a 499
// says the client left, and its line's elapsed_ms says how long it waited. No Dispatch route
// leaves a deadline set on its connection past the end of the body while its handler works (api's
// readFor), and Dispatch shuts down without closing a connection under a request (cmd/dispatch's
// shutdown). A cancel that Dispatch makes - a handler's own context, the server's lifetime -
// leaves it live. w is the writer a handler was given: the walk follows each layer's Unwrap, as
// http.ResponseController does. A Part answers for the request it is a part of and marks nothing:
// the request's own handler marks it, on its goroutine, once its parts are done. A writer this
// package did not wrap, or one that hides what it wraps (api.keyedAnswer, whose answer a key
// keeps), reports false.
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
			if !errors.Is(layer.request.Err(), context.Canceled) {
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
// handler's own context, the server's lifetime - which leaves the request's context live, and a
// writer that hides the request's (api.keyedAnswer). The debug line carries no part of err: its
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

const (
	fieldMethod = "method"

	fieldRoute = "route"

	fieldPath = "path"

	fieldCallerKind = "caller_kind"

	fieldCaller = "caller"

	fieldHost = "host"

	fieldAddress = "address"

	fieldPeer = "peer"

	fieldUserAgent = "user_agent"

	fieldStatus = "status"

	fieldElapsedMS = "elapsed_ms"

	fieldBytesWritten = "bytes"

	fieldDatabaseMS = "db_ms"

	fieldDatabaseCalls = "db_calls"

	fieldDatabaseWaitMS = "db_wait_ms"

	fieldRosterWaitMS = "roster_wait_ms"

	// fieldGitHubCalls counts the requests the request sent to GitHub on its own context, through
	// GitHubTransport, which says what counts as one: the App's REST and GraphQL calls, its
	// installation lookups and token mints, the web app's GitHub reads (/api/github/rest/), and the
	// account link's code exchange, refresh, /user read and revocation (githubapp's buildREST and
	// githuboauth.New wrap it). A redirect the client follows is two requests. A request that sent
	// none records zero.
	fieldGitHubCalls = "github_calls"

	fieldReadShape = "read_shape"

	fieldCredential = "credential"

	fieldMessageID = "message_id"

	fieldEnvoyEnvelopeID = "envoy_envelope_id"

	fieldEnvoyStoredAt = "envoy_stored_at"

	fieldPluginReceiptToAcceptMS = "plugin_receipt_to_accept_ms"

	fieldSearchKey = "search_key"

	fieldSearchShape = "search_shape"

	fieldSearchFallback = "search_fallback"

	fieldCut = "cut"

	fieldWebBuild = "web_build"

	fieldRequestID = "request_id"

	fieldUploadSource = "upload_source"

	fieldArtifactID = "artifact_id"

	fieldArtifactVersion = "artifact_version"

	fieldDispatchMessageID = "dispatch_message_id"

	fieldMessageSource = "message_source"

	fieldInboxDismissed = "inbox_dismissed"

	fieldInboxState = "inbox_state"

	fieldInboxPage = "inbox_page"

	fieldInboxGated = "inbox_gated"

	fieldInboxQuoted = "inbox_quoted"

	fieldAborted = "aborted"

	// fieldRequestStartedAt is the real wall-clock start, only on requests stamped at the root.
	fieldRequestStartedAt = "request_started_at"

	fieldMemberOf = "member_of"
)

// write logs the request's line, the handler having returned at returned, elapsed after it took
// the request, and observes a reply not observed at its first byte (Observer): at the end of its
// last write, or at returned for a handler that wrote nothing. A handler that panicked is
// observed as a 5xx whatever status it wrote, since its client is left a cut connection.
func (rec *recorder) write(r *http.Request, address string, elapsed time.Duration, returned time.Time, aborted bool) {
	rec.mu.Lock()
	kind, id, credential := rec.kind, rec.id, rec.credential
	logID := rec.logID
	searchKey, searchShape, searchFallback, readShape := rec.searchKey, rec.searchShape, rec.searchFallback, rec.readShape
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
		end, observed := cmp.Or(rec.lastWrite, returned), status
		if aborted {
			observed = http.StatusInternalServerError
		}
		rec.observer.observe(rec.method, rec.route, observed, end.Sub(rec.start))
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
		fieldElapsedMS, elapsed.Milliseconds(),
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
	if rec.browserTimingID != "" && kind == KindUser && !aborted && !rec.closedByClient && rec.request.Err() == nil {
		attrs = append(attrs, fieldRequestID, rec.browserTimingID)
	}
	if logID != "" {
		attrs = append(attrs, "log_id", logID)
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
	if aborted {
		attrs = append(attrs, fieldAborted, true)
	}
	if wallStart, ok := r.Context().Value(requestStartKey{}).(time.Time); ok {
		// Format explicitly: slog's text handler truncates time-valued attributes to milliseconds.
		attrs = append(attrs, fieldRequestStartedAt, wallStart.UTC().Format(time.RFC3339Nano))
	}
	rec.log().Info(Message, attrs...)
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

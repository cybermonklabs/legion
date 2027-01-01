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
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/logging"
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

// Message is the message of the line every served request writes. Match it whole
// (`"message":"dispatch: request"`): the previous-shared-token warning's message starts with the
// same words.
const Message = "dispatch: request"

const RolesMessage = "dispatch: roles"

var stderrLogger = slog.New(logging.NewCloudHandler(os.Stderr))

var installed atomic.Pointer[slog.Logger]

func lineLogger() *slog.Logger {
	if logger := installed.Load(); logger != nil {
		return logger
	}
	return stderrLogger
}

func writeLine(logger *slog.Logger, attrs []slog.Attr) {
	if logger == nil {
		logger = lineLogger()
	}
	logger.LogAttrs(context.Background(), slog.LevelInfo, Message, attrs...)
}

// SetOutput makes w the line's output: each line is one Write of one JSON object that ends in a
// newline, from the request's goroutine. It returns the function that puts back the output that
// was in effect. The output is process-wide, so a test that sets it runs beside no other that
// reads or sets it.
func SetOutput(w io.Writer) (restore func()) {
	previous := installed.Swap(slog.New(logging.NewCloudHandler(w)))
	return func() { installed.Store(previous) }
}

// RefusedRoute is the route the line of a request refused before any route read it names
// (Refused), as an unmatched path's line names the router's own "unmatched".
const RefusedRoute = "refused"

// LiveSocketRoute is the route of the page's live socket (GET /ws/live) and DocumentSocketRoute the
// route of a document's socket, the two routes whose line reads what the page names of itself off the
// query (webPageOf), since a browser sets no header on a websocket. Package api mounts each socket
// under its route.
const (
	LiveSocketRoute     = "/ws/live"
	DocumentSocketRoute = "/ws/doc/{room}"
)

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
	AdvancesFormOne     = "one"
	advancesFormKeyword = "keyword"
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

const (
	issueListRoute        = "/api/v2/issues"
	projectIssueListRoute = "/api/v2/projects/{key}/issues"
)

type callerKey struct{}

type startCallerKey struct{}

type recorder struct {
	http.ResponseWriter
	route                  string
	shown                  func(path string) string
	mu                     sync.Mutex
	caller                 callerFacts
	logID                  string
	messageID              string
	envoyEnvelopeID        string
	envoyStoredAt          time.Time
	pluginReceiptAcceptMS  float64
	advancesForm           string
	searchKey              string
	searchShape            string
	searchFallback         string
	overloadRefusal        overloadRefusal
	searchDegraded         string
	searchDegradedCause    string
	nearCopy, relatedCheck notedStep

	uploadArtifactID      string
	uploadArtifactVersion int
	directMessageID       string
	liveViewMessage       bool

	status                                           int
	written                                          int64
	browserTiming                                    bool
	browserTimingID                                  string
	request                                          context.Context
	closedByClient                                   atomic.Bool
	hijacked                                         bool
	flushed                                          bool
	cut                                              CutSource
	answer                                           *AnswerObservation
	answerLine                                       answerLine
	refusal                                          string
	timing                                           Timing
	commit                                           string
	priorities                                       prioritiesLabels
	prioritiesLastWrite                              time.Time
	clock                                            clock.Clock
	start                                            time.Time
	stream                                           streamFacts
	readShape                                        string
	memberRoutes                                     map[string]int
	observer                                         *Observer
	method                                           string
	head                                             bool
	streaming                                        bool
	lastWrite                                        time.Time
	observed                                         bool
	source                                           sourceRead
	logger                                           *slog.Logger
	inboxDismissed, inboxGated, inboxQuoted          int
	inboxDismissedSet, inboxGatedSet, inboxQuotedSet bool
	inboxState                                       InboxState
	inboxPage                                        InboxPage
	ciHeads                                          CIHeads
	ciHeadsSet                                       bool
	edit                                             editFacts
}

type streamFacts struct {
	streamed           bool
	holdStart, holdEnd time.Time
	fetches            int64
	firstByte          time.Time
	rowsAfterFirstByte bool
	end                string
	deadline           time.Time
	cancelled          chan time.Time
	cancelledAt        time.Time
	stopWatch          func() bool
}

type callerFacts struct {
	kind          string
	id            string
	credential    string
	tokenID       string
	actingSession string
	namedSession  string
	provedSession string
}

func (c callerFacts) lineFields() (kind, id, credential string) {
	if c.actingSession != "" {
		return KindSession, c.actingSession, c.kind + ":" + c.id
	}
	return c.kind, c.id, c.credential
}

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
// session list, as roster_wait_ms (api's ReadRouteRoster), the waits of its since reads for a
// safe horizon of the event log, as horizon_wait_ms (api's SinceHorizon, so not the wait of a live
// socket's first subscription), and its requests to GitHub, as github_calls (GitHubTransport).
// horizon_wait_ms overlaps db_ms and db_wait_ms: a request that starts an
// observation of the horizon is charged that observation's statements and its wait for a connection
// there too. They add through the request's context (TimingOf), so work run
// on another context - the server's lifetime, a background worker's, a context Detached masks -
// adds nothing to the line. That work is the listener fetch behind roster_wait_ms and its write of
// the stored copy (api's ReadRouteRoster), the work a request hands to the background, which is a
// broadcast's delivery, a question's answering run and the store of display trees (api's
// DetachedFrom, each on a context that masks the request's line), and a websocket's credential
// checks of its caller, once a second (api's WhileCallerResolves, api.Deps.CredentialCheck). Each
// add is atomic: statements a request runs side by side each add their own time, so db_ms can
// pass elapsed_ms.
// The time is the real clock's, whatever clock elapsed_ms is read on (HandlerOn), but for
// horizon_wait_ms, whose wait runs on the server's own (api.Deps.Clock), and each sum
// is kept in nanoseconds and cut to milliseconds once, when the line is written.
// A query's time runs from its send until its rows are closed, so it includes reading and
// scanning them, and a batch's until its results are closed. A transaction's begin and its
// commit each count as a statement, as does each query of a batch and each copy. A statement
// that pgx prepares first counts once, and the prepare's time is part of that statement's time.
// A wait for a pooled connection includes the time to open a new connection, and a wait that
// failed still counts.
//
// It also holds what a wait for a pooled connection needs to know of its request (connwait):
// whether the request has had one, how long it waited before the first, whether a wait of it was
// refused, whether it has committed and whether it called anything outside. Three of its waits are on
// the line of a request that has them, each the longest of its kind: db_first_wait_ms, up to the
// request's first connection, and db_later_wait_ms, after it, are the waits that connwait bounds, the
// wait of a shared read that the request joined included, which db_wait_ms leaves out;
// db_wait_after_commit_ms began after the request had committed.
//
// A request that the server sends itself for another request, on that one's context, has a Timing of
// its own. What it commits is the outer request's work too, so neither waits under a bound after it.
type Timing struct {
	database    atomic.Int64
	statements  atomic.Int64
	poolWait    atomic.Int64
	rosterWait  atomic.Int64
	horizonWait atomic.Int64
	githubCalls atomic.Int64
	accessCheck atomic.Int64

	connected       atomic.Bool
	unconnectedWait atomic.Int64
	firstWait       atomic.Int64
	laterWait       atomic.Int64
	commits         atomic.Int64
	commitWait      atomic.Int64
	outside         atomic.Bool
	unbounded       atomic.Bool
	refusedWait     atomic.Bool

	outer *Timing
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

// NoteConnection notes that the request has had a pooled connection.
func (t *Timing) NoteConnection() {
	if t != nil && !t.connected.Load() {
		t.connected.Store(true)
	}
}

// Connected reports whether the request has had a pooled connection.
func (t *Timing) Connected() bool { return t != nil && t.connected.Load() }

// AddUnconnectedWait adds one wait of a request that had had no connection until its end, which the
// waits after it take off their bound, and keeps the longest.
func (t *Timing) AddUnconnectedWait(waited time.Duration) {
	if t != nil {
		t.unconnectedWait.Add(int64(waited))
		keepLongest(&t.firstWait, waited)
	}
}

// AddLaterWait keeps the longest bounded wait of a request that had had a connection.
func (t *Timing) AddLaterWait(waited time.Duration) {
	if t != nil {
		keepLongest(&t.laterWait, waited)
	}
}

func keepLongest(kept *atomic.Int64, waited time.Duration) {
	for longest := kept.Load(); int64(waited) > longest; longest = kept.Load() {
		if kept.CompareAndSwap(longest, int64(waited)) {
			return
		}
	}
}

// UnconnectedWait is how long the request has waited in all before its first connection.
func (t *Timing) UnconnectedWait() time.Duration {
	if t == nil {
		return 0
	}
	return time.Duration(t.unconnectedWait.Load())
}

// NoteCommit notes that the request sends a commit of its own work, and that the request it was sent
// for does. TakeBackCommit undoes it where the database proves that the commit stored nothing.
func (t *Timing) NoteCommit() { t.addCommits(1) }

// TakeBackCommit undoes one NoteCommit.
func (t *Timing) TakeBackCommit() { t.addCommits(-1) }

func (t *Timing) addCommits(sent int64) {
	for ; t != nil; t = t.outer {
		t.commits.Add(sent)
	}
}

// Committed reports whether the request has committed work of its own, or is about to.
func (t *Timing) Committed() bool { return t != nil && t.commits.Load() > 0 }

// AddWaitAfterCommit keeps the longest wait for a pooled connection that began after the request
// had committed.
func (t *Timing) AddWaitAfterCommit(waited time.Duration) {
	if t != nil {
		keepLongest(&t.commitWait, waited)
	}
}

// Unbound ends every bound on the request's waits for a pooled connection.
func (t *Timing) Unbound() {
	if t != nil {
		t.unbounded.Store(true)
	}
}

// Unbounded reports whether the request's waits for a pooled connection have no bound: it has
// committed, its answer has begun, it is background work (AsBackground), or it was sent for a request
// whose own waits have none.
func (t *Timing) Unbounded() bool {
	return t != nil && (t.unbounded.Load() || t.Committed() || t.outer.Unbounded())
}

// NoteRefusedWait notes that a wait of the request for a pooled connection was refused.
func (t *Timing) NoteRefusedWait() {
	if t != nil {
		t.refusedWait.Store(true)
	}
}

// RefusedWait reports whether a wait of the request for a pooled connection was refused.
func (t *Timing) RefusedWait() bool { return t != nil && t.refusedWait.Load() }

// CalledOutside reports whether the request has called another service (NoteOutsideCall), GitHub
// among them.
func (t *Timing) CalledOutside() bool {
	return t != nil && (t.outside.Load() || t.githubCalls.Load() > 0)
}

// NoteOutsideCall notes that the request of ctx calls another service, so a refusal of it no longer
// says that nothing ran. A check of the request's own credential is no such call.
func NoteOutsideCall(ctx context.Context) {
	if t := TimingOf(ctx); t != nil {
		t.outside.Store(true)
	}
}

type backgroundKey struct{}

// AsBackground is ctx for work that the server does through one of its own routes and that no caller
// waits for: a request served on it waits for a pooled connection without a bound.
func AsBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// AddRosterWait adds one read of the listener's session list.
func (t *Timing) AddRosterWait(waited time.Duration) {
	if t != nil {
		t.rosterWait.Add(int64(waited))
	}
}

// AddHorizonWait adds one wait of a since read for a safe horizon of the event log.
func (t *Timing) AddHorizonWait(waited time.Duration) {
	if t != nil {
		t.horizonWait.Add(int64(waited))
	}
}

// AddAccessCheck adds one authoritative grant read, or the setting of the rights it found on the
// transaction, to the request's access-check time.
func (t *Timing) AddAccessCheck(spent time.Duration) {
	if t != nil {
		t.accessCheck.Add(int64(spent))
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
// whatever GitHub answers. The App's client (githubapp.New) sends through it its REST and GraphQL
// calls, its installation lookups and token mints and the web app's GitHub reads
// (/api/github/rest/), and the account link's client (githuboauth.New) its code exchange,
// refresh, /user read and revocation, so an answer a client serves from its cache, and a request
// a rate limit holds before it is sent, add nothing, a revalidation GitHub answers 304 adds one,
// and a redirect a client follows is two requests. A shared fetch keeps the values of the context
// of the request that started it (githubapp's ttlCache.get, githubapi's responseCache.read), so
// its requests count on that request's line alone, and on none of those that wait on it, while
// that request still waits on it: the fetch runs on after that request stops waiting, and a
// request it sends once that request's line is written counts on no line. A request
// githubrate.WithoutCounting marks is no request to GitHub (githubapp's download of an artifact
// from the storage GitHub redirects to), and adds nothing.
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
	first := rec.status == 0 && (status >= http.StatusOK || status == http.StatusSwitchingProtocols)
	if first {
		rec.startResponse(status)
	}
	rec.ResponseWriter.WriteHeader(status)
	if first && rec.observer != nil {
		if status == http.StatusSwitchingProtocols {
			rec.observeNow()
		}
		rec.sent()
	}
}

func (rec *recorder) startResponse(status int) {
	rec.status = status
	rec.timing.Unbound()
	if rec.observer != nil {
		rec.streaming = streams(status, rec.Header())
	}
	if !rec.browserTiming || rec.closedByClient.Load() || rec.request.Err() != nil {
		return
	}
	if status != http.StatusNotModified && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		return
	}
	rec.mu.Lock()
	person := rec.caller.kind == KindUser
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

// Write passes body on to the server's writer and counts what it took. A write puts its bytes in
// the server's buffer, where they wait for a flush, so on a streamed answer it marks no first byte
// (FlushError does).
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
		written, err = io.Copy(writerOnly{rec}, body)
	} else {
		if rec.status == 0 {
			rec.startResponse(http.StatusOK)
		}
		source := body
		if rec.observer != nil && rec.streaming && !rec.observed {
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

type writerOnly struct{ io.Writer }

// FlushError flushes the underlying response writer and returns its error, so
// http.ResponseController.Flush sees failures through this layer. A flush before any write sends
// the implicit 200's headers where the writer beneath can flush, so there it starts the response
// as that write would; through one that cannot, it sends nothing, and the status the handler
// writes after it is still the answer's. It notes that the answer has been flushed, which
// serveLogged's last flush reads. On a streamed answer (StartStream) the first flush that
// succeeds after a body byte was written is the answer's first byte, read on the request's clock:
// the client has the byte from then on, and not from the write that buffered it. A HEAD answer,
// whose body net/http drops, has no first byte.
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
	if err == nil && rec.written > 0 && rec.stream.streamed && !rec.head && rec.stream.firstByte.IsZero() {
		rec.stream.firstByte = rec.clock.Now()
	}
	rec.sent()
	if err != nil {
		rec.browserTimingID = ""
	}
	return err
}

func (rec *recorder) Flush() {
	_ = rec.FlushError()
}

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
		rec.timing.Unbound()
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

func (rec *recorder) sending() {
	if rec.observer != nil && rec.streaming {
		rec.observeNow()
	}
}

func (rec *recorder) sent() {
	if rec.observer == nil || (rec.observed && rec.priorities.api == 0) {
		return
	}
	now := rec.clock.Now()
	if !rec.observed {
		rec.lastWrite = now
	}
	if rec.priorities.api != 0 {
		rec.prioritiesLastWrite = now
	}
}

func (rec *recorder) observeNow() {
	if rec.observed {
		return
	}
	rec.observed = true
	status := rec.status
	if EndedByReadDeadline(rec.request) {
		status = http.StatusServiceUnavailable
	}
	rec.observer.observe(rec.method, rec.route, status, rec.clock.Now().Sub(rec.start))
}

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

// HandlerOn serves one route and logs the request when it ends. route is the route's own pattern
// (`/api/v1/issues/{key}`), mounted once, so the line groups a route's requests together whatever
// ids their paths carry. A handler that panics (an artifact download whose store fails mid-stream
// aborts with http.ErrAbortHandler) still writes its line, marked aborted=true, as the panic
// passes on to net/http, unless the request was marked closed by its client (MarkClosedByClient):
// that line reads 499 and carries no aborted, whether the handler ended its body by panicking or
// not. Under the answer boundary (httpanswer), the line reads the answer's one outcome
// (AnswerObservation.Outcome): a write-deadline cut and an unexpected panic that the boundary
// recovered outrank that mark, and the line keeps the status sent and reads aborted=true. The
// line's address is the caller's as Dispatch keys it (auth.ForwardedAddress). Each request's
// database time is charged to its caller on shares (Shares), nil charging nothing.
//
// Each request is timed on clk, nil being clock.Real(). Its line goes to logger, nil being the
// line's output as it is when the line is written (SetOutput, else stderr), and the one debug line
// of a request its client closed (ClosedByClient) goes to logger too, nil being the default logger.
// A server that writes its own lines to a logger of its own (api's Deps.Logger) writes its requests'
// lines there too.
func HandlerOn(route string, next http.Handler, clk clock.Clock, logger *slog.Logger, shares *Shares) http.Handler {
	clk = cmp.Or[clock.Clock](clk, clock.Real())
	shown := func(path string) string { return logform.Path(route, path) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLogged(w, r, route, shown, auth.ForwardedAddress, next, clk, logger, shares)
	})
}

// HandlerFunc is HandlerFuncOn with a nil clock and a nil logger.
func HandlerFunc(route string, next http.HandlerFunc, shares *Shares) http.HandlerFunc {
	return HandlerFuncOn(route, next, nil, nil, shares)
}

// HandlerFuncOn is HandlerOn for a handler function.
func HandlerFuncOn(route string, next http.HandlerFunc, clk clock.Clock, logger *slog.Logger, shares *Shares) http.HandlerFunc {
	handler := HandlerOn(route, next, clk, logger, shares)
	return handler.ServeHTTP
}

// Unserved is HandlerFunc for an address that no route serves. Its line's path keeps the words of
// known, and hides every other part.
func Unserved(route string, known *logform.Words, next http.HandlerFunc, shares *Shares) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveLogged(w, r, route, known.Path, auth.ForwardedAddress, next, clock.Real(), nil, shares)
	}
}

// Refused answers r with refuse, written before any route of the server read r, and logs the
// request as HandlerOn logs a route's, so the line holds the same fields and each request's database
// time is charged on shares as a route's is: the middleware around the router refuses there a
// request from a trusted proxy whose X-Forwarded-For that proxy could not have written, and no
// route's handler ever sees it. Its route is RefusedRoute, and its address is the connection's
// own: the header that would name another is the one refused. Its path keeps the words of known, as
// Unserved's does.
func Refused(w http.ResponseWriter, r *http.Request, known *logform.Words, refuse http.HandlerFunc, shares *Shares) {
	serveLogged(w, r, RefusedRoute, known.Path, auth.PeerAddress, refuse, clock.Real(), nil, shares)
}

// BufferBeforeChunkingSize is how many body bytes net/http buffers before it chunks an answer: an
// answer that ends within them goes out whole, with a Content-Length.
const BufferBeforeChunkingSize = 2048

type commitKey struct{}

// WithCommit sets the serving build on the server's base context, so carrying it costs no
// per-request allocation. Unstamped builds use an empty commit.
func WithCommit(ctx context.Context, commit string) context.Context {
	return context.WithValue(ctx, commitKey{}, commit)
}

func commitOf(ctx context.Context) string {
	commit, _ := ctx.Value(commitKey{}).(string)
	return commit
}

func serveLogged(w http.ResponseWriter, r *http.Request, route string, shown func(path string) string, address func(*http.Request) string, next http.Handler, clk clock.Clock, logger *slog.Logger, shares *Shares) {
	start := clk.Now()
	caller, resolved := r.Context().Value(startCallerKey{}).(callerFacts)
	if !resolved {
		caller = callerFacts{kind: KindAnonymous}
	}
	bounded := boundaryOf(w)
	var answer *AnswerObservation
	if bounded != nil {
		answer = bounded.AnswerObservation()
	}
	if answer != nil && answer.Route == "" {
		answer.Route = route
	}
	rec := &recorder{
		ResponseWriter: w,
		route:          route,
		shown:          shown,
		caller:         caller,
		request:        r.Context(),
		head:           r.Method == http.MethodHead,
		browserTiming:  wantsBrowserTiming(r, route),
		clock:          clk,
		start:          start,
		logger:         logger,
		answer:         answer,
		commit:         commitOf(r.Context()),
	}
	if observer := observerOf(r.Context()); observer != nil {
		rec.observer, rec.method = observer, r.Method
	}
	rec.timing.outer = TimingOf(r.Context())
	if r.Context().Value(backgroundKey{}) != nil {
		rec.timing.Unbound()
	}
	completed := false
	defer func() {
		returned := clk.Now()
		aborted := !completed
		peer := address(r)
		if answer != nil && answer.complete == nil {
			rec.answerLine = answerLine{recorder: rec, request: r, address: peer, elapsed: returned.Sub(start), returned: returned, aborted: aborted, shares: shares}
			answer.complete = &rec.answerLine
			return
		}
		rec.write(r, peer, returned.Sub(start), returned, aborted, shares)
	}()
	next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), callerKey{}, rec)))
	if rec.browserTiming && rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	if rec.hijacked || (!rec.flushed && rec.written <= BufferBeforeChunkingSize) {
		completed = true
		return
	}
	if bounded != nil {
		bounded.BeginLastFlush()
	}
	err := rec.FlushError()
	if err == nil || errors.Is(err, http.ErrNotSupported) || rec.closedByClient.Load() || MarkClosedByClient(rec) {
		completed = true
		return
	}
	if rec.stream.streamed {
		rec.stream.end = StreamEndWrite
	}
	panic(http.ErrAbortHandler)
}

// NotePrioritiesForm labels a read before it can fail, so failures keep the form they tried.
// Call it on the handler's goroutine before any response write.
func NotePrioritiesForm(ctx context.Context, api prioritiesAPI, form PrioritiesForm) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.priorities = prioritiesLabels{api, form}
		rec.prioritiesLastWrite = time.Time{}
	}
}

func Note(ctx context.Context, kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	caller := &rec.caller
	switch {
	case kind == KindSession && caller.kind == KindSharedToken:
		caller.credential = KindSharedToken
	case kind == KindSession && (caller.kind == KindToken || caller.kind == KindService || caller.kind == KindBrokerToken):
		caller.credential = caller.kind + ":" + caller.id
	case kind != KindSession:
		caller.credential = ""
	}
	caller.kind, caller.id = kind, id
	caller.tokenID, caller.actingSession = "", ""
	rec.mu.Unlock()
}

// Arrived answers when the request of ctx reached its route, before anything read its caller or its
// body, on the clock the route is logged on. It is false for a request no route logs.
func Arrived(ctx context.Context) (time.Time, bool) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return time.Time{}, false
	}
	return rec.start, true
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

// NoteToken is Note for a token credential whose own id keys the request's database-time charge
// (Shares) while the access line keeps kind and id: a personal token (KindToken, owner,
// agent_tokens.id or agent_read_tokens.id) or a Kubernetes service-account token (KindService,
// subject, verified jti else bound pod uid). An empty tokenID leaves the charge to the line's
// address. A later session note (Note with KindSession) promotes this credential to the line's
// credential field and charges the session, as after Note, and so does NoteActingSession, which
// leaves Caller's answer as it is.
func NoteToken(ctx context.Context, kind, id, tokenID string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller = callerFacts{kind: kind, id: id, tokenID: tokenID}
	rec.mu.Unlock()
}

// NoteBrokerToken is Note for a secrets-broker access token naming writer (person, service or
// results run), proved, the session the token proves (ciphertoken.Caller.Session), and session,
// the session its requests are charged to: proved, or for a delegated token the session that acts
// for that one (ciphertoken.Caller.ActingSession, core.BrokerTokenActor). When session is non-empty,
// the access line writes caller_kind=session caller=<session> credential=broker-token:<writer> and
// Shares charges the session, while Caller keeps returning (KindBrokerToken, writer) until a later
// Note replaces the caller (as core.Server.BearerSessionActor does on writes, and core.BrokerTokenActor
// for a Legion daemon's own token), so search_records keeps holding a broker token's search to the
// person it acts for, and a daemon's to its session. When session is empty, the line keeps
// caller_kind=broker-token caller=<writer> and Shares charges the line's address.
func NoteBrokerToken(ctx context.Context, writer, proved, session string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller = callerFacts{kind: KindBrokerToken, id: writer, actingSession: session, provedSession: proved}
	rec.mu.Unlock()
}

// NoteActingSession notes the session that a request names, in its session parameter or as its
// body's actor, where the server accepts that session for the request, or, for a repeat that a
// request's key answers, the session that the keyed layer stored with the key (ActingSession).
// It charges the request to that session in place of a personal token, a service-account token
// or the shared token.
// For a token that NoteToken noted, the access line writes caller_kind=session caller=<session>
// credential=<kind>:<id> (token:<owner> or service:<subject>) and Shares charges the session, while
// Caller keeps returning the token's kind and id, so a search record and a command run's origin
// keep the token's person. For the shared token it notes the session as Note(KindSession, session)
// does. A later Note replaces the caller, as it replaces any. On a request whose caller is no such
// credential (a person, a session, a broker token or no credential) it changes neither the line nor
// the charge; ActingSession reads from it whether a broker token's request names the session that
// the token proved.
func NoteActingSession(ctx context.Context, session string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller.namedSession = session
	switch rec.caller.kind {
	case KindToken, KindService:
		rec.caller.actingSession = session
	case KindSharedToken:
		rec.caller.credential = KindSharedToken
		rec.caller.kind, rec.caller.id = KindSession, session
		rec.caller.tokenID, rec.caller.actingSession = "", ""
	}
	rec.mu.Unlock()
}

// ActingSession is the session the request's line is charged to where the request itself names it:
// the one a personal or service-account token, or the shared token, acts for, as NoteActingSession
// or a Note of KindSession put it there, and the one a broker token proved, where NoteActingSession
// noted that the request names it as well. It is "" for a broker token's request that names no
// session, and for any other caller. It is cut as Shares cuts it (ClipID), since a
// request may name an id as long as its body. The keyed layer stores it with a request's key when
// the request commits a write and when its answer is stored. From then on, each answer of the key
// to a repeat whose content it has matched, sent with a personal token, a service-account token or
// the shared token, is charged to that session. Where the key holds none, or the repeat's body was
// not read, the repeat is charged as its own sender's request.
func ActingSession(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	kind, id, credential := rec.caller.lineFields()
	if kind != KindSession {
		return ""
	}
	switch credentialKind, _, _ := strings.Cut(credential, ":"); credentialKind {
	case KindToken, KindService, KindSharedToken:
		return ClipID(id)
	case KindBrokerToken:
		if rec.caller.namedSession == id {
			return ClipID(id)
		}
	}
	return ""
}

// ChargedSession is the session the request's line is charged to, cut as Shares cuts it (ClipID):
// the session a broker token proved, whether or not the request names it, or for a delegated token
// the session that acts for it, the one a token acts for (NoteActingSession), or the one a Note of
// KindSession named. It is "" for a line charged to no session, and for a context no request made.
// A search's record stores it beside its caller, which for a broker token is the person or the
// service that many sessions share (Caller), except for a delegated token, whose search the
// record holds to the session the token proved (ProvedSession).
func ChargedSession(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	kind, id, _ := rec.caller.lineFields()
	if kind != KindSession {
		return ""
	}
	return ClipID(id)
}

// ProvedSession is the session a broker token proved (ciphertoken.Caller.Session), cut as Shares
// cuts it (ClipID). For a delegated token it is the session the token acts for, where ChargedSession
// is the session that sends the request. It is "" for any other caller, also once a later Note
// replaces the broker token.
func ProvedSession(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.caller.kind != KindBrokerToken {
		return ""
	}
	return ClipID(rec.caller.provedSession)
}

// WithCaller is ctx for a request the server makes itself for a caller it already resolved, such
// as an agent's read of a route for its run's person (core's AgentListener.serveRead): that
// request's line names kind and id, and its database time is charged to them, as after Note,
// where a request no client sent would name no one and be charged to an empty address. A Note on
// the request replaces that caller, as the last resolution wins on any request.
func WithCaller(ctx context.Context, kind, id string) context.Context {
	return context.WithValue(ctx, startCallerKey{}, callerFacts{kind: kind, id: id})
}

// Caller is whom the authentication layer noted on ctx's request (Note, NoteToken,
// NoteBrokerToken): the kind and the id of the last noting, the id as it was noted, before the
// line masks and cuts it (shownID). A search's record reads it, so a broker token whose proved
// session was noted through NoteBrokerToken still reports (KindBrokerToken, writer) here, and a
// token whose acting session NoteActingSession noted still reports its own kind and id, until a
// later Note replaces the caller, keeping search_records' person-visibility rule intact while the
// access line and Shares name the session. For a Legion daemon's own token such a Note follows at
// once, so its search's record is its session's. A request nothing was noted on, a context no request
// made and one Detached masks answer KindAnonymous and "", which is what the line of a request
// nothing was noted on names.
func Caller(ctx context.Context) (kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return KindAnonymous, ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.caller.kind, rec.caller.id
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
	return rec != nil && rec.closedByClient.Load()
}

// ClientEnded reports whether ctx has itself ended canceled because the client it works for left. For
// a request, ctx carries the request's line and the request's own context has ended canceled: its
// client ended it while its handler ran (MarkClosedByClient), or net/http did once the handler
// returned. For a socket, the context that ends with it has ended canceled (EndsWithItsClient). A
// context no request made, one Detached masks, and a context.WithoutCancel of the request's context,
// which carries its line but never ends, answer false. A child of that last one, which the server
// cancels itself, answers true once the client has left. A request that the read deadline ended
// (ErrReadDeadline) answers false.
// Once a stream's recorded deadline is reached (Stream.Deadline), the end of its request is the server's
// timeout, and ClientEnded reports false.
func ClientEnded(ctx context.Context) bool {
	if ctx.Err() != context.Canceled {
		return false
	}
	socket, _ := ctx.Value(socketEndKey{}).(context.Context)
	return requestEnded(ctx) || socket != nil && socket.Err() == context.Canceled
}

func requestEnded(ctx context.Context) bool {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil || !endedByClient(rec.request) {
		return false
	}
	rec.mu.Lock()
	deadline := rec.stream.deadline
	rec.mu.Unlock()
	return deadline.IsZero() || time.Now().Before(deadline)
}

type socketEndKey struct{}

// EndsWithItsClient returns ctx, a context that ends when a socket ends, marked so that its end counts
// as the client's (ClientEnded) for each statement that runs on it or on a child of it. net/http ends
// no request's context while the handler that took over its connection runs, so a socket's own context
// is the only sign that its client left. A child that the server cancels alone, as it does to stop one
// subscription, has no such end.
func EndsWithItsClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, socketEndKey{}, ctx)
}

// MarkClientEnded marks the line of ctx's request closed by its client when that client has ended the
// request: it ended while a statement ran on ctx, so the line says StatusClientClosed whatever that
// statement then answers, a result included, and whatever the handler then writes. The end of a socket
// marks nothing, since its line names the upgrade. store's request-abort handler calls it, on pgx's
// context-watcher goroutine, when it takes over such a statement; the mark is an atomic, so the line
// reads it from the handler's goroutine.
func MarkClientEnded(ctx context.Context) {
	if ctx.Err() == context.Canceled && requestEnded(ctx) {
		ctx.Value(callerKey{}).(*recorder).closedByClient.Store(true)
	}
}

// Detached returns ctx with its request's recorder and its socket's end masked (ClientEnded), so a
// caller resolved on it names no one on the line. A connection that resolves its caller again on its credential check
// (usecases.WhileCallerResolves: the document socket and the live socket, every api.Deps.CredentialCheck)
// does so on it: the line names the caller the request was admitted as, and a check that resolves
// only the bearer's credential would otherwise replace the session the request named.
func Detached(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, callerKey{}, (*recorder)(nil)), socketEndKey{}, nil)
}

// KeepCaller returns a function that puts back the caller ctx's request names now, with the session
// it is charged to. A check that resolves the request's credential again on the request's own line
// (core.CallerStillResolves) calls it after that resolution, which notes the credential alone and
// so drops the session the request named. Unlike Detached, it leaves the check's statements
// counted on the line. A write that runs again calls it before each run, so a session that only an
// earlier run accepted is neither charged nor stored with the request's key.
func KeepCaller(ctx context.Context) (restore func()) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return func() {}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	kept := rec.caller
	return func() {
		rec.mu.Lock()
		rec.caller = kept
		rec.mu.Unlock()
	}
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

const searchCausePrefix = "search_"

// NoteSearchDegraded records the mark of a search's answer on its request's line: reason, the value
// of the answer's degraded member, which the line names as search_degraded, and cause, the
// reason's cause, which it names under the field search_<reason> and leaves out where it is empty.
// A later call replaces what an earlier one recorded. Both are fixed words, never text a caller
// wrote.
func NoteSearchDegraded(ctx context.Context, reason, cause string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchDegraded, rec.searchDegradedCause = reason, cause
	rec.mu.Unlock()
}

// The words an issue create's line names its steps by (NoteCreateSteps). The near-copy gate is
// CreateStepRan for a read that answered, CreateStepBound for one its bound ended (or whose
// request went away under it), CreateStepFailed for one that failed, and CreateStepExternal for an
// import of a GitHub issue, which no gate reads. The related-item check is CreateStepRan once it
// ran after the create's commit, and CreateStepRefused for a create answered before its commit:
// the gate's 409, or any later refusal, so no check ran.
const (
	CreateStepRan      = "ran"
	CreateStepBound    = "bound"
	CreateStepFailed   = "failed"
	CreateStepExternal = "external"
	CreateStepRefused  = "refused"
)

// CreateStep is one step of an issue create as its line names it (NoteCreateSteps): Step, one of
// the CreateStep words, and MS, how long the create waited on the step in milliseconds, nil for a
// step that did not run (CreateStepExternal, CreateStepRefused). AnswerMS and EmbedMS are the
// related-item check's alone. AnswerMS is how long the check took from the moment it chose its
// answer to the moment that answer was ready, its work after the choice (fillRelatedItems), nil
// where it chose none. EmbedMS is how long its embedding call to the model provider ran, which
// starts with the create's request and runs beside both steps, nil where no call ran.
type CreateStep struct {
	Step     string
	MS       *int
	AnswerMS *int
	EmbedMS  *int
}

type notedStep struct {
	step     string
	ms       int
	timed    bool
	answerMS int
	answered bool
	embedMS  int
	embedded bool
}

func noted(step CreateStep) notedStep {
	kept := notedStep{step: step.Step}
	if step.MS != nil {
		kept.ms, kept.timed = *step.MS, true
	}
	if step.AnswerMS != nil {
		kept.answerMS, kept.answered = *step.AnswerMS, true
	}
	if step.EmbedMS != nil {
		kept.embedMS, kept.embedded = *step.EmbedMS, true
	}
	return kept
}

func (s notedStep) attrs(attrs []slog.Attr, stepName, msName, answerName, embedName string) []slog.Attr {
	if s.step == "" {
		return attrs
	}
	attrs = append(attrs, slog.String(stepName, s.step))
	if s.timed {
		attrs = append(attrs, slog.Int(msName, s.ms))
	}
	if s.answered {
		attrs = append(attrs, slog.Int(answerName, s.answerMS))
	}
	if s.embedded {
		attrs = append(attrs, slog.Int(embedName, s.embedMS))
	}
	return attrs
}

// NoteCreateSteps records on an issue create's line (POST /api/v1/issues, POST /api/v2/issues)
// the two searches the create makes of its project: nearCopy, the near-copy gate before its
// write, as near_copy_step and near_copy_ms, and relatedCheck, the related-item check after its
// commit, as related_check_step and related_check_ms, each _ms left off for a step that did not
// run, with the check's time from its choice of answer to its answer as related_answer_ms where it
// chose one and its embedding call as related_embed_ms where one ran. The create calls it once
// its gate has answered, naming the check CreateStepRefused, so any answer it makes before its
// commit names both, and again once the check has run, before it writes its answer; a later call
// replaces the earlier, as NoteSearch's does. A create answered before its gate's turn (a body it
// refuses, an import Dispatch already holds) names neither.
func NoteCreateSteps(ctx context.Context, nearCopy, relatedCheck CreateStep) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.nearCopy, rec.relatedCheck = noted(nearCopy), noted(relatedCheck)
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

const unmatchedMember = "unmatched"

// NoteMemberRoute counts on its request's line one member of a read of several single reads (graph's
// ReferenceRead), under the route that serves that single read: the line names each route once
// with its count, as member_routes, since a member that answered below 500 writes no line of its own
// (Member). route is the registered pattern without its method, which is always GET, as Member takes
// it, or "" for a member that no route serves or that the request does not take, which counts as
// unmatched. The line writes route as it is given, so it must hold no text of the request. Then the
// field is no longer than the routes are many, however many members a request names.
func NoteMemberRoute(ctx context.Context, route string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	if rec.memberRoutes == nil {
		rec.memberRoutes = map[string]int{}
	}
	rec.memberRoutes[cmp.Or(route, unmatchedMember)]++
	rec.mu.Unlock()
}

func routeCounts(counts map[string]int) string {
	named := make([]string, 0, len(counts))
	for _, route := range slices.Sorted(maps.Keys(counts)) {
		named = append(named, route+"="+strconv.Itoa(counts[route]))
	}
	return strings.Join(named, ",")
}

// NoteOverloadRefusal records that the request's answer refuses work to stay within a limit, under
// the refusal's error code and the wait that it ended, which OverloadRefusalsMetric counts once for
// the answer. A later call replaces the earlier.
func NoteOverloadRefusal(ctx context.Context, code string, wait RefusedWait) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.overloadRefusal = overloadRefusal{code: code, wait: wait}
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

// NoteRefusal records name, the wire name of a refusal written to w, on the line of the request w
// answers, so the line carries it as code. It follows each layer's Unwrap to the request's
// recorder, as MarkClosedByClient does. A Part records nothing, since a part's answer is a member
// of its request's answer and not that answer, and nor does a writer this package did not wrap
// and that hides what it wraps (a buffer, httptest.ResponseRecorder), whose answer is not sent as
// the request's. A RefusalHolder is handed the name and the walk goes no further. The last call
// wins. The line masks name and cuts it to fieldBytes (ClipShown).
func NoteRefusal(w http.ResponseWriter, name string) {
	for {
		switch layer := w.(type) {
		case *recorder:
			layer.mu.Lock()
			layer.refusal = name
			layer.mu.Unlock()
			return
		case Part:
			return
		case RefusalHolder:
			layer.HoldRefusal(name)
			return
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return
		}
	}
}

// NoteAdvancesForm records on ctx's request's line the form of an issue list's advances filter, as
// advances_form, from what the listing read of it (api's ParseAdvancesFilter): priorities, how many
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
// fetched (Fetched). first_byte_ms is the first flush that carried a body byte to the client, a
// moment the recorder reads itself (FlushError), named only where the stream reported that a fetch
// after that flush returned a row (RowsAfterFirstByte): an answer whose every row was read before
// its first byte, or whose bytes no flush carried before it ended, is judged to its
// last. stream_end is the cause of an early end (End). The zero
// Stream, which a context that carries no line gets, records nothing. Call its methods on the
// handler's goroutine, where the recorder's writes are made: the line reads what they recorded
// when the handler returns.
type Stream struct{ rec *recorder }

// StartStream says that ctx's request answers with a stream, and gives the stream its hand on the
// line: a streamed answer's line names stream_fetches and the fields Stream's methods record, and
// the line of any other answer names none of them. The stream calls it before it writes, writes
// its body through the writer's Write and flushes it through its Flush, whose first flush after a
// body byte is the answer's first byte. A context that carries no line, or one Detached masks,
// gets the zero Stream.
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

// RowsAfterFirstByte records that a fetch which returned a row ended after the answer's first
// byte: the client had bytes before the stream read the list's last row, so its line names
// first_byte_ms. The stream calls it after each fetch that returns a row; a call before the first
// flush that carried a byte records nothing.
func (s Stream) RowsAfterFirstByte() {
	if s.rec != nil && !s.rec.stream.firstByte.IsZero() {
		s.rec.stream.rowsAfterFirstByte = true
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
// streamed listing: CompressAnswers calls it when a gzip trailer fails on any route, so the line
// names stream_end beside aborted=true without adding stream_fetches to a non-stream route. On a
// streamed answer, Stream.End and NoteStreamEnd write the same field, and a cancel at or after
// the stream's deadline still names StreamEndTimeout.
func NoteStreamEnd(ctx context.Context, cause string) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.stream.end = cause
	}
}

// Deadline records the deadline the stream sets for reads and writes on its connection.
// The deadline uses the real clock, and a later call replaces it. net/http cancels the
// request's context if a read or write meets the deadline. The recorder compares the
// time of the cancel with the deadline and logs stream_end=timeout and aborted=true
// if the deadline cuts the stream short. A cancel before the deadline is a client close.
func (s Stream) Deadline(at time.Time) {
	if s.rec == nil {
		return
	}
	stream := &s.rec.stream
	s.rec.mu.Lock()
	stream.deadline = at
	s.rec.mu.Unlock()
	if stream.cancelled == nil {
		cancelled := make(chan time.Time, 1)
		stream.cancelled = cancelled
		stream.stopWatch = context.AfterFunc(s.rec.request, func() { cancelled <- time.Now() })
	}
}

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

// CIHeads counts the heads a read of Dispatch's CI record read: Whole, those no gap touches;
// NotWhole, those a gap touches; Unknown, those the record holds no row of; Failed, those whose
// read failed.
type CIHeads struct {
	Whole, NotWhole, Unknown, Failed int
}

// NoteCIHeads adds counts to its request's line, as ci_heads_whole, ci_heads_not_whole,
// ci_heads_unknown and ci_heads_failed: a read that reads the record more than once (the results
// read's scopes) adds each count to the line's. A context with no recorder, the merge bot gate's
// among them, does nothing.
func NoteCIHeads(ctx context.Context, counts CIHeads) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.ciHeads.Whole += counts.Whole
	rec.ciHeads.NotWhole += counts.NotWhole
	rec.ciHeads.Unknown += counts.Unknown
	rec.ciHeads.Failed += counts.Failed
	rec.ciHeadsSet = true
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

// RefusalHolder is a writer that holds back the answer it wraps: NoteRefusal hands it the
// refusal's name and walks no further, and it names the refusal on the request's line once its
// answer goes out.
type RefusalHolder interface {
	HoldRefusal(name string)
}

// ClientFollower is a writer that holds a request's answer back (core.KeyedAnswer) and names the writer
// it stands in for. follows is false where the work behind it runs on past its client: a failure of
// that work is then never the client's close.
type ClientFollower interface {
	ClientWriter() (w http.ResponseWriter, follows bool)
}

func requestRecorder(w http.ResponseWriter) (rec *recorder, part bool) {
	for {
		switch layer := w.(type) {
		case *recorder:
			return layer, part
		case Part:
			w, part = layer.PartOf(), true
		case ClientFollower:
			client, follows := layer.ClientWriter()
			if !follows {
				return nil, part
			}
			w = client
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return nil, part
		}
	}
}

func endedByClient(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled) && !EndedByReadDeadline(ctx)
}

// MarkClosedByClient reports whether the client of the request that w answers closed it before
// its answer, and when it did, gives the request's line StatusClientClosed in place of the status
// the request is answered with, whether that status was written before the close or after it.
// It changes nothing the client is sent. It reads the request's own context, which only the client,
// a deadline set on its connection and the answer boundary's read deadline end while the handler
// runs. The read deadline ends it with its own cause (ErrReadDeadline), which is never the
// client's close: MarkClosedByClient reports false for it. net/http cancels it when the
// connection fails a read or a write: the client closed the connection, half-closed its side (a
// read that meets the end of the stream), or reset the stream, or a deadline set on the connection
// ran out. A client that gives up waiting - a page at its own deadline, a proxy at its timeout -
// closes the same way, so a 499 says the client left, and its line's elapsed_ms says how long it
// waited. Streamed listings set one deadline for reading and writing and record that same deadline
// on the log line (Stream.Deadline). A cancel at or after it is the server's timeout:
// MarkClosedByClient reports false, and the line of an early end reads stream_end=timeout and
// aborted=true. A cancel before it is the client's close. Dispatch shuts down without closing a
// connection under a request (cmd/dispatch's shutdown). A cancel that Dispatch makes - a handler's
// own context, the server's lifetime - leaves it live. w is the writer a handler was given: the
// walk follows each layer's Unwrap, as http.ResponseController does. A Part answers for the
// request it is a part of and marks nothing: the request's own handler marks it, on its goroutine,
// once its parts are done. A writer this package did not wrap, or one that holds the answer of
// work that runs on past its client (ClientFollower), reports false. A streamed listing that ends
// the body it has begun when its client closes panics with http.ErrAbortHandler
// after it marks the request closed, so net/http drops the connection and a client that only
// half-closed does not read the cut body as whole; the line of a marked request reads 499 and
// carries no aborted, unless the answer boundary recorded an outcome that outranks it
// (AnswerObservation.Outcome).
func MarkClosedByClient(w http.ResponseWriter) bool {
	return markClosedByClient(w) != nil
}

func markClosedByClient(w http.ResponseWriter) *recorder {
	rec, part := requestRecorder(w)
	if rec == nil || rec.answer.outranksClientClose() || !endedByClient(rec.request) {
		return nil
	}
	if part {
		return rec
	}
	if rec.timedOut() {
		return nil
	}
	rec.closedByClient.Store(true)
	if rec.answer != nil {
		rec.answer.Record(ClientClosed)
	}
	return rec
}

const closedByClientMessage = "dispatch: request closed by its client"

// ClosedByClient reports whether err failed the request w answers because the request had ended
// before its answer, so that a guard of a warning or error line writes none: its own client closed
// it, or the answer boundary's read deadline ended it.
//
// Its client closed it (a page that navigated away, a closed tab, a search the bar replaced): err
// is context.Canceled, a 57014 (query_canceled) or pgconn.ErrConnClosed, and the
// client ended the request (MarkClosedByClient). Whether a 57014 came from the server's cancel of
// the statement (store's request-abort handler) or from the statement's own bound, which can end
// it while that cancel is on its way, the request's own context decides, as store.ClientLeft's
// does. pgconn.ErrConnClosed is what a statement answers on a connection that handler closed
// because it did not keep it, whatever context the request ran the statement on.
// When it did, the request's line says StatusClientClosed and one debug line stands in for the
// warning or error line a failure writes, written to the logger the request's line goes to
// (HandlerOn); for a Part, the line and the logger are its request's, and that request's handler
// marks the line. The caller still answers the request as it answers any other failure, so a
// client that only half-closed its side and still reads gets the error rather than an empty 200
// that would read as success (net/http ends the request's context on that half-close too). Any
// other failure that reaches a request its client also ended, as a dependency's answer can land
// together with the close, is that failure and reports false; so does a cancel the client did not
// cause - a handler's own context, the server's lifetime - which leaves the request's context
// live, a cancel at or after the deadline a stream
// recorded (Stream.Deadline), which is the server's timeout, and a writer that holds the
// answer of work that runs on past its client (ClientFollower). The debug line carries no part of
// err: its chain carries whatever the request wrapped it in, the caller's own identity among it, and
// the request line already names the route and the caller (CodeQL go/clear-text-logging).
//
// The read deadline ended it: err is ErrReadDeadline, or one of the errors above on a request whose
// context ended with that cause. It marks no client close and writes no debug line, since the
// boundary answers the request with its 503.
func ClosedByClient(w http.ResponseWriter, err error) bool {
	if errors.Is(err, ErrReadDeadline) {
		return true
	}
	if !errors.Is(err, context.Canceled) && !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) && !errors.Is(err, pgconn.ErrConnClosed) {
		return false
	}
	if rec := markClosedByClient(w); rec != nil {
		rec.log().Debug(closedByClientMessage)
		return true
	}
	rec, _ := requestRecorder(w)
	return rec != nil && EndedByReadDeadline(rec.request)
}

// Member writes the line of one member of a read of several single reads (graph's
// ReferenceRead) whose single read answered a server fault (5xx), beside the line of the
// request it is a member of, which reads 200: the route and status that single read's own line
// would read had it been sent alone, so a reader of the log's statuses still sees the fault. r is
// that request, whose line names it as member_of and whose caller, host, address, peer and user
// agent the member's line repeats. route is the single read's registered pattern and path its
// escaped path, with no query; written is the member's answer in bytes, and elapsed its own time.
// The member's store time and its requests to GitHub stay on the request's line, which counted
// them, so this line carries none.
// A member that answered below 500 writes no line, and nor does a member of a request its client
// closed, whose own line reads StatusClientClosed for them all. The line is written as the
// request's own line is and goes where it goes (writeLine).
func Member(r *http.Request, route, path string, status int, elapsed time.Duration, written int) {
	if status < http.StatusInternalServerError {
		return
	}
	kind, id, credential, enclosing, commit := KindAnonymous, "", "", "", ""
	var logger *slog.Logger
	if rec, _ := r.Context().Value(callerKey{}).(*recorder); rec != nil {
		if errors.Is(rec.request.Err(), context.Canceled) {
			return
		}
		rec.mu.Lock()
		kind, id, credential = rec.caller.lineFields()
		rec.mu.Unlock()
		enclosing, commit = rec.route, rec.commit
		logger = rec.logger
	}
	attrs := make([]slog.Attr, 0, 15)
	attrs = append(attrs,
		slog.String(fieldMethod, http.MethodGet),
		slog.String(fieldRoute, route),
		slog.String(fieldPath, ClipShown(logform.Path(route, path))),
		slog.String(fieldCallerKind, kind),
		slog.String(fieldCaller, shownID(id)),
		slog.String(fieldHost, ClipShown(r.Host)),
		slog.String(fieldAddress, ClipShown(auth.ForwardedAddress(r))),
		slog.String(fieldPeer, ClipShown(auth.PeerAddress(r))),
		slog.String(fieldUserAgent, ClipShown(r.UserAgent())),
		slog.Int(fieldStatus, status),
		slog.Int64(fieldElapsedMS, elapsed.Milliseconds()),
		slog.Int(fieldBytesWritten, written),
		slog.String(fieldCommit, commit),
		slog.String(fieldMemberOf, enclosing),
	)
	if credential != "" {
		attrs = append(attrs, slog.String(fieldCredential, credential))
	}
	writeLine(logger, attrs)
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
	fieldFirstWaitMS    = "db_first_wait_ms"
	fieldLaterWaitMS    = "db_later_wait_ms"
	fieldCommitWaitMS   = "db_wait_after_commit_ms"

	fieldRosterWaitMS = "roster_wait_ms"

	fieldHorizonWaitMS = "horizon_wait_ms"

	fieldGitHubCalls = "github_calls"

	fieldAccessCheckMS = "access_check_ms"

	fieldAccessCheckNS = "access_check_ns"

	fieldCommit = "commit"

	fieldReadShape = "read_shape"

	fieldCredential = "credential"

	fieldMessageID = "message_id"

	fieldEnvoyEnvelopeID = "envoy_envelope_id"

	fieldEnvoyStoredAt = "envoy_stored_at"

	fieldPluginReceiptToAcceptMS = "plugin_receipt_to_accept_ms"

	fieldSearchKey = "search_key"

	fieldSearchShape = "search_shape"

	fieldSearchFallback = "search_fallback"

	fieldSearchDegraded = "search_degraded"

	fieldNearCopyStep = "near_copy_step"
	fieldNearCopyMS   = "near_copy_ms"

	fieldRelatedCheckStep = "related_check_step"
	fieldRelatedCheckMS   = "related_check_ms"
	fieldRelatedAnswerMS  = "related_answer_ms"
	fieldRelatedEmbedMS   = "related_embed_ms"

	fieldCut = "cut"

	fieldWriteMS = "write_ms"

	fieldWebBuild   = "web_build"
	fieldWebBrowser = "web_browser"
	fieldWebTab     = "web_tab"
	fieldWebRead    = "web_read"
	fieldStartedAt  = "started_at"

	fieldQueryKeys = "query_keys"

	fieldAdvancesForm = "advances_form"

	fieldStreamHoldStartMS = "stream_hold_start_ms"
	fieldStreamHoldMS      = "stream_hold_ms"

	fieldStreamFetches = "stream_fetches"

	fieldFirstByteMS = "first_byte_ms"

	fieldStreamEnd = "stream_end"

	fieldEditQueueWaitMS   = "edit_queue_wait_ms"
	fieldEditLockWaitMS    = "edit_lock_wait_ms"
	fieldEditLockHeldMS    = "edit_lock_held_ms"
	fieldEditLoadMS        = "edit_load_ms"
	fieldEditServersWaitMS = "edit_servers_wait_ms"
	fieldEditDocumentOpen  = "edit_document_open"
	fieldEditHistoryBytes  = "edit_history_bytes"
	fieldEditOperations    = "edit_operations"
	fieldEditDocumentBytes = "edit_document_bytes"

	fieldRequestID = "request_id"

	fieldLogID = "log_id"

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

	fieldCode = "code"

	fieldCIHeadsWhole    = "ci_heads_whole"
	fieldCIHeadsNotWhole = "ci_heads_not_whole"
	fieldCIHeadsUnknown  = "ci_heads_unknown"
	fieldCIHeadsFailed   = "ci_heads_failed"

	fieldAborted = "aborted"

	fieldContinuation = "continuation"

	fieldMemberOf = "member_of"

	fieldMemberRoutes = "member_routes"
)

func (rec *recorder) write(r *http.Request, address string, elapsed time.Duration, returned time.Time, aborted bool, shares *Shares) {
	rec.mu.Lock()
	caller := rec.caller
	logID := rec.logID
	searchKey, searchShape, searchFallback, readShape := rec.searchKey, rec.searchShape, rec.searchFallback, rec.readShape
	searchDegraded, searchDegradedCause := rec.searchDegraded, rec.searchDegradedCause
	nearCopy, relatedCheck := rec.nearCopy, rec.relatedCheck
	advancesForm := rec.advancesForm
	messageID := rec.messageID
	envelopeID, storedAt, elapsedMs := rec.envoyEnvelopeID, rec.envoyStoredAt, rec.pluginReceiptAcceptMS
	uploadArtifactID, uploadArtifactVersion := rec.uploadArtifactID, rec.uploadArtifactVersion
	directMessageID, liveViewMessage := rec.directMessageID, rec.liveViewMessage
	cut, refusal := rec.cut, rec.refusal
	inboxDismissed, inboxDismissedSet := rec.inboxDismissed, rec.inboxDismissedSet
	inboxState, inboxPage := rec.inboxState, rec.inboxPage
	inboxGated, inboxGatedSet := rec.inboxGated, rec.inboxGatedSet
	inboxQuoted, inboxQuotedSet := rec.inboxQuoted, rec.inboxQuotedSet
	ciHeads, ciHeadsSet := rec.ciHeads, rec.ciHeadsSet
	edit := rec.edit
	overloadRefusal := rec.overloadRefusal
	memberRoutes := routeCounts(rec.memberRoutes)
	rec.mu.Unlock()
	closedByClient, deadlineCut, readDeadline := rec.closedByClient.Load(), false, false
	writeMS := int64(0)
	hasWriteMS := false
	if rec.answer != nil {
		if closedByClient {
			rec.answer.Record(ClientClosed)
		}
		outcome := rec.answer.Outcome
		closedByClient, deadlineCut, readDeadline = outcome == ClientClosed, outcome == DeadlineCut, outcome == ReadDeadline
		aborted = outcome != Answered && !closedByClient && !readDeadline
		if rec.answer.Status != 0 {
			rec.status = rec.answer.Status
		}
		if rec.answer.FixedBody != 0 {
			rec.written = rec.answer.FixedBody
		}
		refusal = cmp.Or(rec.answer.Refusal, refusal)
		if rec.answer.Whole && !rec.answer.CommittedAt.IsZero() {
			ended := cmp.Or(rec.answer.ReturnedAt, returned)
			writeMS = max(ended.Sub(rec.answer.CommittedAt).Milliseconds(), 0)
			hasWriteMS = true
		}
	}
	status := rec.status
	switch {
	case closedByClient:
		status = StatusClientClosed
	case status == 0:
		status = http.StatusOK
		if aborted {
			status = http.StatusInternalServerError
		}
	}
	if rec.observer != nil && !rec.observed {
		observedEnd, observed := cmp.Or(rec.lastWrite, returned), status
		if aborted && !closedByClient {
			observed = http.StatusInternalServerError
		}
		rec.observer.observe(rec.method, rec.route, observed, observedEnd.Sub(rec.start))
	}
	if rec.observer != nil && overloadRefusal.code != "" {
		rec.observer.refused(rec.method, rec.route, status, overloadRefusal)
	}
	if rec.observer != nil && rec.priorities.api != 0 {
		observed := status
		if aborted {
			observed = http.StatusInternalServerError
		}
		rec.observer.observePriorities(observed, cmp.Or(rec.prioritiesLastWrite, returned).Sub(rec.start), rec.priorities)
	}
	database := time.Duration(rec.timing.database.Load())
	lineKind, lineID, lineCredential := caller.lineFields()
	attrs := make([]slog.Attr, 0, 31)
	attrs = append(attrs,
		slog.String(fieldMethod, ClipShown(r.Method)),
		slog.String(fieldRoute, rec.route),
		slog.String(fieldPath, ClipShown(rec.shown(r.URL.EscapedPath()))),
		slog.String(fieldCallerKind, lineKind),
		slog.String(fieldCaller, shownID(lineID)),
		slog.String(fieldHost, ClipShown(r.Host)),
		slog.String(fieldAddress, ClipShown(address)),
		slog.String(fieldPeer, ClipShown(auth.PeerAddress(r))),
		slog.String(fieldUserAgent, ClipShown(r.UserAgent())),
		slog.Int(fieldStatus, status),
		slog.Int64(fieldElapsedMS, elapsed.Milliseconds()),
		slog.Int64(fieldBytesWritten, rec.written),
		slog.Int64(fieldDatabaseMS, database.Milliseconds()),
		slog.Int64(fieldDatabaseCalls, rec.timing.statements.Load()),
		slog.Int64(fieldDatabaseWaitMS, time.Duration(rec.timing.poolWait.Load()).Milliseconds()),
		slog.Int64(fieldRosterWaitMS, time.Duration(rec.timing.rosterWait.Load()).Milliseconds()),
		slog.Int64(fieldHorizonWaitMS, time.Duration(rec.timing.horizonWait.Load()).Milliseconds()),
		slog.Int64(fieldGitHubCalls, rec.timing.githubCalls.Load()),
		slog.String(fieldCommit, rec.commit),
	)
	for _, longest := range []struct {
		field  string
		waited *atomic.Int64
	}{
		{fieldFirstWaitMS, &rec.timing.firstWait},
		{fieldLaterWaitMS, &rec.timing.laterWait},
		{fieldCommitWaitMS, &rec.timing.commitWait},
	} {
		if waited := time.Duration(longest.waited.Load()).Milliseconds(); waited > 0 {
			attrs = append(attrs, slog.Int64(longest.field, waited))
		}
	}
	if spent := rec.timing.accessCheck.Load(); spent > 0 {
		attrs = append(attrs, slog.Int64(fieldAccessCheckMS, time.Duration(spent).Milliseconds()), slog.Int64(fieldAccessCheckNS, spent))
	}
	if readShape != "" {
		attrs = append(attrs, slog.String(fieldReadShape, readShape))
	}
	if memberRoutes != "" {
		attrs = append(attrs, slog.String(fieldMemberRoutes, memberRoutes))
	}
	if lineCredential != "" {
		attrs = append(attrs, slog.String(fieldCredential, lineCredential))
	}
	if messageID != "" {
		attrs = append(attrs, slog.String(fieldMessageID, messageID))
	}
	if envelopeID != "" {
		attrs = append(attrs, slog.String(fieldEnvoyEnvelopeID, envelopeID))
	}
	if !storedAt.IsZero() {
		attrs = append(attrs, slog.String(fieldEnvoyStoredAt, storedAt.Format(time.RFC3339Nano)), slog.Float64(fieldPluginReceiptToAcceptMS, elapsedMs))
	}
	if searchKey != "" {
		attrs = append(attrs, slog.String(fieldSearchKey, searchKey))
	}
	if searchShape != "" {
		attrs = append(attrs, slog.String(fieldSearchShape, searchShape))
	}
	if searchFallback != "" {
		attrs = append(attrs, slog.String(fieldSearchFallback, searchFallback))
	}
	if searchDegraded != "" {
		attrs = append(attrs, slog.String(fieldSearchDegraded, searchDegraded))
		if searchDegradedCause != "" {
			attrs = append(attrs, slog.String(searchCausePrefix+searchDegraded, searchDegradedCause))
		}
	}
	attrs = nearCopy.attrs(attrs, fieldNearCopyStep, fieldNearCopyMS, "", "")
	attrs = relatedCheck.attrs(attrs, fieldRelatedCheckStep, fieldRelatedCheckMS, fieldRelatedAnswerMS, fieldRelatedEmbedMS)
	if ciHeadsSet {
		attrs = append(attrs, slog.Int(fieldCIHeadsWhole, ciHeads.Whole), slog.Int(fieldCIHeadsNotWhole, ciHeads.NotWhole),
			slog.Int(fieldCIHeadsUnknown, ciHeads.Unknown), slog.Int(fieldCIHeadsFailed, ciHeads.Failed))
	}
	switch word := cut.word(); {
	case deadlineCut:
		attrs = append(attrs, slog.String(fieldCut, "write_deadline"))
	case readDeadline:
		attrs = append(attrs, slog.String(fieldCut, "read_deadline"))
	case word != "":
		attrs = append(attrs, slog.String(fieldCut, word))
	}
	if hasWriteMS {
		attrs = append(attrs, slog.Int64(fieldWriteMS, writeMS))
	}
	attrs = webPageOf(rec.route, r).attrs(attrs, rec.start)
	var query url.Values
	if r.Method == http.MethodGet && r.URL.RawQuery != "" && slices.Contains(issueListRoutes, rec.route) {
		query = r.URL.Query()
	}
	if keys := queryKeys(query); keys != "" {
		attrs = append(attrs, slog.String(fieldQueryKeys, keys))
	}
	if advancesForm != "" {
		attrs = append(attrs, slog.String(fieldAdvancesForm, advancesForm))
	}
	if rec.stream.streamed {
		attrs = rec.streamAttrs(attrs, returned, aborted)
	} else if rec.stream.end != "" {
		attrs = append(attrs, slog.String(fieldStreamEnd, rec.stream.end))
	}
	attrs = edit.attrs(attrs)
	if rec.browserTimingID != "" && caller.kind == KindUser && !aborted && !closedByClient && rec.request.Err() == nil {
		attrs = append(attrs, slog.String(fieldRequestID, rec.browserTimingID))
	}
	if logID != "" {
		attrs = append(attrs, slog.String(fieldLogID, logID))
	}
	if caller.kind == KindUser && !aborted {
		if uploadArtifactID != "" {
			attrs = append(attrs, slog.String(fieldUploadSource, contracts.DispatchFilePickerUploadSource), slog.String(fieldArtifactID, uploadArtifactID), slog.Int(fieldArtifactVersion, uploadArtifactVersion))
		}
		if directMessageID != "" {
			attrs = append(attrs, slog.String(fieldDispatchMessageID, directMessageID))
			if liveViewMessage {
				attrs = append(attrs, slog.String(fieldMessageSource, contracts.DispatchLiveViewMessageSource))
			}
		}
	}
	if caller.kind == KindUser && status >= http.StatusOK && status < http.StatusMultipleChoices && !aborted {
		if inboxDismissedSet {
			attrs = append(attrs, slog.Int(fieldInboxDismissed, inboxDismissed))
		}
		if word := inboxState.word(); word != "" {
			attrs = append(attrs, slog.String(fieldInboxState, word))
		}
		if word := inboxPage.word(); word != "" {
			attrs = append(attrs, slog.String(fieldInboxPage, word))
		}
		if inboxGatedSet {
			attrs = append(attrs, slog.Int(fieldInboxGated, inboxGated))
		}
		if inboxQuotedSet {
			attrs = append(attrs, slog.Int(fieldInboxQuoted, inboxQuoted))
		}
	}
	if refusal != "" {
		attrs = append(attrs, slog.String(fieldCode, ClipShown(refusal)))
	}
	if aborted && !closedByClient {
		attrs = append(attrs, slog.Bool(fieldAborted, true))
	}
	if page := continuationPage(rec.route, query); page != "" {
		attrs = append(attrs, slog.String(fieldContinuation, page))
	}
	kind, id := caller.charged(address)
	shares.charge(kind, id, database)
	attrs = appendRequestStart(attrs, r)
	if rec.stream.stopWatch != nil {
		rec.stream.stopWatch()
	}
	writeLine(rec.logger, attrs)
}

func (rec *recorder) streamAttrs(attrs []slog.Attr, end time.Time, aborted bool) []slog.Attr {
	stream := &rec.stream
	if !stream.holdStart.IsZero() {
		released := stream.holdEnd
		if released.IsZero() {
			released = end
		}
		attrs = append(attrs,
			slog.Int64(fieldStreamHoldStartMS, stream.holdStart.Sub(rec.start).Milliseconds()),
			slog.Int64(fieldStreamHoldMS, released.Sub(stream.holdStart).Milliseconds()))
	}
	attrs = append(attrs, slog.Int64(fieldStreamFetches, stream.fetches))
	if stream.rowsAfterFirstByte {
		attrs = append(attrs, slog.Int64(fieldFirstByteMS, stream.firstByte.Sub(rec.start).Milliseconds()))
	}
	cause := stream.end
	if (aborted || cause != "") && rec.timedOut() {
		cause = StreamEndTimeout
	}
	if cause != "" {
		attrs = append(attrs, slog.String(fieldStreamEnd, cause))
	}
	return attrs
}

var issueListRoutes = []string{"/api/v1/issues", issueListRoute, projectIssueListRoute}

var issueListQueryKeys = []string{
	"advances", "after", "ancestor", "as_of", "changed_after", "claim", "closed_before", "closed_from", "closed_since",
	"closed_to", "continuation", "include", "key", "label", "limit", "moved", "offset", "open", "open_asks", "order",
	"own", "page_token", "parent", "pinned", "priority", "project", "q", "ref", "roots", "route_status", "session",
	"sort", "status", "unread", "updated_from", "updated_since", "updated_to",
}

func queryKeys(query url.Values) string {
	if len(query) == 0 {
		return ""
	}
	var used []string
	for _, key := range issueListQueryKeys {
		if query.Has(key) {
			used = append(used, key)
		}
	}
	return strings.Join(used, ",")
}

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

func wantsBrowserTiming(r *http.Request, route string) bool {
	values := r.Header.Values(contracts.DispatchTimingHeader)
	if len(values) != 1 || values[0] != "1" {
		return false
	}
	return contracts.AllowsDispatchTiming(r.Method, route)
}

const (
	webIdentifierBytes = 64
	startedAtLayout    = "2006-01-02T15:04:05.000Z07:00"
)

type webPage struct{ build, browser, tab, read string }

func webPageOf(route string, r *http.Request) webPage {
	page := webPage{
		build:   r.Header.Get(contracts.DispatchWebBuildHeader),
		browser: r.Header.Get(contracts.DispatchWebBrowserHeader),
		tab:     r.Header.Get(contracts.DispatchWebTabHeader),
		read:    r.Header.Get(contracts.DispatchWebReadHeader),
	}
	if route == LiveSocketRoute || route == DocumentSocketRoute {
		query := r.URL.Query()
		page.build = cmp.Or(page.build, query.Get(contracts.LiveSocketWebBuildParam))
		page.browser = cmp.Or(page.browser, query.Get(contracts.SocketWebBrowserParam))
		page.tab = cmp.Or(page.tab, query.Get(contracts.SocketWebTabParam))
	}
	page.build = ClipShown(page.build)
	page.browser = webIdentifier(page.browser)
	page.tab = webIdentifier(page.tab)
	if !slices.Contains(contracts.DispatchWebReads, page.read) {
		page.read = ""
	}
	return page
}

func (page webPage) attrs(attrs []slog.Attr, start time.Time) []slog.Attr {
	if page == (webPage{}) {
		return attrs
	}
	for _, field := range [...]struct{ key, value string }{
		{fieldWebBuild, page.build},
		{fieldWebBrowser, page.browser},
		{fieldWebTab, page.tab},
		{fieldWebRead, page.read},
	} {
		if field.value != "" {
			attrs = append(attrs, slog.String(field.key, field.value))
		}
	}
	return append(attrs, slog.String(fieldStartedAt, start.UTC().Format(startedAtLayout)))
}

func webIdentifier(sent string) string {
	if len(sent) > webIdentifierBytes {
		return ""
	}
	for _, letter := range []byte(sent) {
		switch {
		case '0' <= letter && letter <= '9', 'a' <= letter && letter <= 'z', 'A' <= letter && letter <= 'Z', letter == '-':
		default:
			return ""
		}
	}
	return sent
}

// ClipID cuts an id that a caller wrote to fieldBytes, dropping a rune the cut splits. Whatever tells
// callers apart takes it: the share a request is charged to, and a search's record, whose caller id
// and session say whose search it is. It masks nothing, since a mask gives two ids that hold a
// credential's form one text. The record keeps the id byte for byte for text a database column can
// store, and with each run of bytes that are not UTF-8, and each U+0000, replaced before the cut
// (searchorigin).
func ClipID(id string) string {
	if len(id) <= fieldBytes {
		return id
	}
	return strings.ToValidUTF8(id[:fieldBytes], "")
}

// ClipShown masks each credential of a known form in a text that a caller wrote and then cuts it to
// fieldBytes, for a text that is only shown: each such field of the line, and the client of a search's
// record.
func ClipShown(text string) string {
	text, _ = credentialform.MaskCut(text, fieldBytes)
	return text
}

func shownID(id string) string {
	if len(id) == fieldBytes {
		return credentialform.MaskCutAgain(id, fieldBytes)
	}
	return ClipShown(id)
}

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

const (
	KindUser        = "user"
	KindSession     = "session"
	KindToken       = "token"
	KindService     = "service"
	KindBrokerToken = "broker-token"
	KindSharedToken = "shared-token"
	KindAnonymous   = "anonymous"
)

const Message = "dispatch: request"

const RefusedRoute = "refused"

const LiveSocketRoute = "/ws/live"

const fieldBytes = 256

const StatusClientClosed = 499

type callerKey struct{}

type recorder struct {
	http.ResponseWriter
	route                 string
	mu                    sync.Mutex
	caller                callerFacts
	logID                 string
	messageID             string
	envoyEnvelopeID       string
	envoyStoredAt         time.Time
	pluginReceiptAcceptMS float64
	searchKey             string
	searchShape           string
	searchFallback        string

	uploadArtifactID      string
	uploadArtifactVersion int
	directMessageID       string
	liveViewMessage       bool

	status                                           int
	written                                          int64
	browserTiming                                    bool
	browserTimingID                                  string
	request                                          context.Context
	closedByClient                                   bool
	cut                                              CutSource
	timing                                           Timing
	readShape                                        string
	observer                                         *Observer
	clock                                            clock.Clock
	start                                            time.Time
	method                                           string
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
}

type callerFacts struct {
	kind          string
	id            string
	credential    string
	tokenID       string
	brokerSession string
}

func (c callerFacts) lineFields() (kind, id, credential string) {
	if c.kind == KindBrokerToken && c.brokerSession != "" {
		return KindSession, c.brokerSession, KindBrokerToken + ":" + c.id
	}
	return c.kind, c.id, c.credential
}

func (rec *recorder) log() *slog.Logger {
	if rec.logger == nil {
		return slog.Default()
	}
	return rec.logger
}

type Timing struct {
	database    atomic.Int64
	statements  atomic.Int64
	poolWait    atomic.Int64
	rosterWait  atomic.Int64
	githubCalls atomic.Int64
}

func TimingOf(ctx context.Context) *Timing {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return nil
	}
	return &rec.timing
}

func (t *Timing) AddDatabase(spent time.Duration, statements int) {
	if t == nil {
		return
	}
	t.database.Add(int64(spent))
	t.statements.Add(int64(statements))
}

func (t *Timing) AddPoolWait(waited time.Duration) {
	if t != nil {
		t.poolWait.Add(int64(waited))
	}
}

func (t *Timing) AddRosterWait(waited time.Duration) {
	if t != nil {
		t.rosterWait.Add(int64(waited))
	}
}

type gitHubCallsKey struct{}

func CountGitHubCalls(ctx context.Context) (context.Context, *atomic.Int64) {
	count := new(atomic.Int64)
	return context.WithValue(ctx, gitHubCallsKey{}, count), count
}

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
	if rec.observer != nil {
		rec.streaming = streams(status, rec.Header())
	}
	if !rec.browserTiming || rec.closedByClient || rec.request.Err() != nil {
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

func (rec *recorder) sending() {
	if rec.observer != nil && rec.streaming {
		rec.observeNow()
	}
}

func (rec *recorder) sent() {
	if rec.observer != nil && !rec.observed {
		rec.lastWrite = rec.clock.Now()
	}
}

func (rec *recorder) observeNow() {
	if rec.observed {
		return
	}
	rec.observed = true
	rec.observer.observe(rec.method, rec.route, rec.status, rec.clock.Now().Sub(rec.start))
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

func (rec *recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

type requestStartKey struct{}

func RecordRequestStart(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestStartKey{}, time.Now())))
	})
}

func Handler(route string, next http.Handler, shares *Shares) http.Handler {
	return HandlerOn(route, next, nil, nil, shares)
}

func HandlerOn(route string, next http.Handler, clk clock.Clock, logger *slog.Logger, shares *Shares) http.Handler {
	clk = cmp.Or[clock.Clock](clk, clock.Real())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLogged(w, r, route, auth.ForwardedAddress, next, clk, logger, shares)
	})
}

func HandlerFunc(route string, next http.HandlerFunc, shares *Shares) http.HandlerFunc {
	return HandlerFuncOn(route, next, nil, nil, shares)
}

func HandlerFuncOn(route string, next http.HandlerFunc, clk clock.Clock, logger *slog.Logger, shares *Shares) http.HandlerFunc {
	handler := HandlerOn(route, next, clk, logger, shares)
	return handler.ServeHTTP
}

func Refused(w http.ResponseWriter, r *http.Request, refuse http.HandlerFunc, shares *Shares) {
	serveLogged(w, r, RefusedRoute, peerAddress, refuse, clock.Real(), nil, shares)
}

func serveLogged(w http.ResponseWriter, r *http.Request, route string, address func(*http.Request) string, next http.Handler, clk clock.Clock, logger *slog.Logger, shares *Shares) {
	start := clk.Now()
	rec := &recorder{
		ResponseWriter: w,
		route:          route,
		caller:         callerFacts{kind: KindAnonymous},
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
		rec.write(r, address(r), returned.Sub(start), returned, !completed, shares)
	}()
	next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), callerKey{}, rec)))
	if rec.browserTiming && rec.status == 0 {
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
	caller.tokenID, caller.brokerSession = "", ""
	rec.mu.Unlock()
}

func NoteDirectSend(ctx context.Context, id, envelopeID string) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.mu.Lock()
		rec.messageID = id
		rec.envoyEnvelopeID = envelopeID
		rec.mu.Unlock()
	}
}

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
// credential field and charges the session, as after Note.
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
// results run) and proving session (ciphertoken.Caller.Session). When session is non-empty, the
// access line writes caller_kind=session caller=<session> credential=broker-token:<writer> and
// Shares charges the session, while Caller keeps returning (KindBrokerToken, writer) until a later
// Note replaces the caller (as bearerSessionActor does on writes), so search_records keeps holding
// a broker token's search to the person it acts for. When session is empty, the line keeps
// caller_kind=broker-token caller=<writer> and Shares charges the line's address.
func NoteBrokerToken(ctx context.Context, writer, session string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.caller = callerFacts{kind: KindBrokerToken, id: writer, brokerSession: session}
	rec.mu.Unlock()
}

func Caller(ctx context.Context) (kind, id string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return KindAnonymous, ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.caller.kind, rec.caller.id
}

func RouteOf(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	return rec.route
}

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

func MarkedClosedByClient(ctx context.Context) bool {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	return rec != nil && rec.closedByClient
}

func Detached(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerKey{}, (*recorder)(nil))
}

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

func SearchShape(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.searchShape
}

func NoteSearchFallback(ctx context.Context, fallback string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchFallback = fallback
	rec.mu.Unlock()
}

func NoteReadShape(ctx context.Context, shape string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.readShape = shape
	rec.mu.Unlock()
}

type CutSource uint8

const (
	CutFromAsOf CutSource = iota + 1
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

type InboxState uint8

const (
	InboxStateUnread InboxState = iota + 1
	InboxStateInbox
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

func NoteInboxState(ctx context.Context, state InboxState) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxState = state
	rec.mu.Unlock()
}

type InboxPage uint8

const (
	InboxPageFirst InboxPage = iota + 1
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

func NoteInboxQuoted(ctx context.Context, n int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.inboxQuoted, rec.inboxQuotedSet = n, true
	rec.mu.Unlock()
}

type Part interface {
	PartOf() http.ResponseWriter
}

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

func MarkClosedByClient(w http.ResponseWriter) bool {
	return markClosedByClient(w) != nil
}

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

const closedByClientMessage = "dispatch: request closed by its client"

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
		kind, id, credential = rec.caller.lineFields()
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

	fieldCIHeadsWhole    = "ci_heads_whole"
	fieldCIHeadsNotWhole = "ci_heads_not_whole"
	fieldCIHeadsUnknown  = "ci_heads_unknown"
	fieldCIHeadsFailed   = "ci_heads_failed"

	fieldAborted = "aborted"

	fieldRequestStartedAt = "request_started_at"

	fieldMemberOf = "member_of"
)

func (rec *recorder) write(r *http.Request, address string, elapsed time.Duration, returned time.Time, aborted bool, shares *Shares) {
	rec.mu.Lock()
	caller := rec.caller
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
	ciHeads, ciHeadsSet := rec.ciHeads, rec.ciHeadsSet
	rec.mu.Unlock()
	status := rec.status
	switch {
	case rec.closedByClient:
		status = StatusClientClosed
	case status == 0:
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
	database := time.Duration(rec.timing.database.Load()).Milliseconds()
	lineKind, lineID, lineCredential := caller.lineFields()
	attrs := []any{
		fieldMethod, Clip(r.Method),
		fieldRoute, rec.route,
		fieldPath, Clip(r.URL.EscapedPath()),
		fieldCallerKind, lineKind,
		fieldCaller, Clip(lineID),
		fieldHost, Clip(r.Host),
		fieldAddress, Clip(address),
		fieldPeer, peerAddress(r),
		fieldUserAgent, Clip(r.UserAgent()),
		fieldStatus, status,
		fieldElapsedMS, elapsed.Milliseconds(),
		fieldBytesWritten, rec.written,
		fieldDatabaseMS, database,
		fieldDatabaseCalls, rec.timing.statements.Load(),
		fieldDatabaseWaitMS, time.Duration(rec.timing.poolWait.Load()).Milliseconds(),
		fieldRosterWaitMS, time.Duration(rec.timing.rosterWait.Load()).Milliseconds(),
		fieldGitHubCalls, rec.timing.githubCalls.Load(),
	}
	if readShape != "" {
		attrs = append(attrs, fieldReadShape, readShape)
	}
	if lineCredential != "" {
		attrs = append(attrs, fieldCredential, lineCredential)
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
	if ciHeadsSet {
		attrs = append(attrs, fieldCIHeadsWhole, ciHeads.Whole, fieldCIHeadsNotWhole, ciHeads.NotWhole,
			fieldCIHeadsUnknown, ciHeads.Unknown, fieldCIHeadsFailed, ciHeads.Failed)
	}
	if word := cut.word(); word != "" {
		attrs = append(attrs, fieldCut, word)
	}
	if build := pageBuild(rec.route, r); build != "" {
		attrs = append(attrs, fieldWebBuild, Clip(build))
	}
	if rec.browserTimingID != "" && caller.kind == KindUser && !aborted && !rec.closedByClient && rec.request.Err() == nil {
		attrs = append(attrs, fieldRequestID, rec.browserTimingID)
	}
	if logID != "" {
		attrs = append(attrs, "log_id", logID)
	}
	if caller.kind == KindUser && status == http.StatusCreated && !aborted {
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
	if caller.kind == KindUser && status >= http.StatusOK && status < http.StatusMultipleChoices && !aborted {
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
	kind, key := caller.chargeKey(address)
	shares.charge(kind, key, database)
	if wallStart, ok := r.Context().Value(requestStartKey{}).(time.Time); ok {
		attrs = append(attrs, fieldRequestStartedAt, wallStart.UTC().Format(time.RFC3339Nano))
	}
	rec.log().Info(Message, attrs...)
}

func wantsBrowserTiming(r *http.Request, route string) bool {
	values := r.Header.Values(contracts.DispatchTimingHeader)
	if len(values) != 1 || values[0] != "1" {
		return false
	}
	return contracts.AllowsDispatchTiming(r.Method, route)
}

func peerAddress(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return Clip(r.RemoteAddr)
}

func pageBuild(route string, r *http.Request) string {
	if build := r.Header.Get(contracts.DispatchWebBuildHeader); build != "" || route != LiveSocketRoute {
		return build
	}
	return r.URL.Query().Get(contracts.LiveSocketWebBuildParam)
}

func Clip(text string) string {
	if len(text) <= fieldBytes {
		return text
	}
	return strings.ToValidUTF8(text[:fieldBytes], "")
}

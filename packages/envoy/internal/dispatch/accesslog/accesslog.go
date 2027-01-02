package accesslog

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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

//carry:part stream.go

//carry:part notes.go

// The pages of a continued issue list that its line names as continuation (continuationPage), so
// a reader of the log tells a continued list's first pages and later pages apart, which query_keys
// cannot: it names continuation=false as it names continuation=true.
const (
	// ContinuationFirst is a request to one of the two issue lists of /api/v2 whose query holds no
	// page_token and continuation=true: a first page that asks to keep its list.
	ContinuationFirst = "first"
	// ContinuationLater is a request to one of the two issue lists of /api/v2 whose query holds a
	// page_token that is no place in an order (NotePlacePage): a later page of a kept list.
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
	listQueryKeys          string
	placePage              bool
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
	dryRun                                           bool
	comparison                                       []slog.Attr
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

//carry:part stream.go

//carry:part caller.go

func (rec *recorder) log() *slog.Logger {
	if rec.logger == nil {
		return slog.Default()
	}
	return rec.logger
}

//carry:part timing.go

//carry:part response_writer.go

//carry:part handler.go

//carry:part notes.go

//carry:part caller.go

//carry:part handler.go

//carry:part notes.go

//carry:part caller.go

//carry:part handler.go

//carry:part client_closed.go

//carry:part caller.go

//carry:part notes.go

//carry:part stream.go

//carry:part inbox.go

//carry:part notes.go

//carry:part inbox.go

//carry:part notes.go

//carry:part client_closed.go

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

	fieldDryRun = "dry_run"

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
	fieldEditAgain         = "edit_again_under_lock"
	fieldEditLoadedTwice   = "edit_loaded_twice"
	fieldEditRuns          = "edit_runs"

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
	listQueryKeys, placePage := rec.listQueryKeys, rec.placePage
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
		rec.observer.observe(rec.method, rec.observedRoute(), observed, observedEnd.Sub(rec.start))
	}
	if rec.observer != nil && overloadRefusal.code != "" {
		rec.observer.refused(rec.method, rec.observedRoute(), status, overloadRefusal)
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
	if keys := cmp.Or(queryKeys(query), listQueryKeys); keys != "" {
		attrs = append(attrs, slog.String(fieldQueryKeys, keys))
	}
	if advancesForm != "" {
		attrs = append(attrs, slog.String(fieldAdvancesForm, advancesForm))
	}
	if rec.dryRun {
		attrs = append(attrs, slog.Bool(fieldDryRun, true))
	}
	attrs = append(attrs, rec.comparison...)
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
	if page := continuationPage(rec.route, query); page != "" && !placePage {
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

//carry:part stream.go

var issueListRoutes = []string{"/api/v1/issues", issueListRoute, projectIssueListRoute}

var issueListQueryKeys = []string{
	"advances", "after", "ancestor", "as_of", "changed_after", "check_in", "claim", "closed_before", "closed_from", "closed_since",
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

//carry:part handler.go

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

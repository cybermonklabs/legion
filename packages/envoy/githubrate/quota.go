package githubrate

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	json "encoding/json/v2"
	"io"
	"log/slog"
	"math"
	"math/bits"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	quotaSlots = 8
	quotaGrace = 5 * time.Minute

	QuotaRefusalMsg       = "github_quota_refusal"
	QuotaInspectionGapMsg = "github_quota_inspection_gap"
	// QuotaNonRateRefusalMsg is written once for each answer GitHub refused for something other
	// than a rate limit (a 401, a 403 of a non-rate message), naming its kind (NonRatePermission
	// and the rest), so a census of refusals by credential shows it. It is a message of its own,
	// never QuotaRefusalMsg, so no reader of rate refusals counts it.
	QuotaNonRateRefusalMsg = "github_quota_non_rate_refusal"
	// QuotaSeenMsg is written once per source and clock hour, at the first answer the observer
	// sees from that source in that hour, so a reader can tell a credential's hour with no
	// refusal from an hour this process never saw it.
	QuotaSeenMsg = "github_quota_seen"
	// UnknownInstallation is the installation a line or a series names for a credential the
	// process cannot name: a token it did not mint and no App's JSON Web Token.
	UnknownInstallation = "unknown"
)

// QuotaSource is one budget answers are counted under: the installation (app-<id> for a call
// signed with an App's JSON Web Token, empty where the process cannot name the credential), the
// resource, and the App the credential belongs to, where the process minted it or signed with it.
type QuotaSource struct {
	Installation, Resource string
	App                    string
}

type QuotaResponse struct {
	QuotaSource
	At                     time.Time
	Status                 int
	Used, Remaining, Limit int
	Reset                  time.Time
	Kind                   LimitKind
	// NonRate is the kind of a refusal of no rate (NonRatePermission and the rest), empty for an
	// answer that is no such refusal.
	NonRate   string
	RequestID string
}

type QuotaWindow struct {
	QuotaSource
	Slot                   int
	Used, Remaining, Limit int
	Utilization            float64
	Reset, ObservedAt      time.Time
	LatestAt               time.Time
}

// QuotaRefusal is one source's refusals of one class: the time of the latest and how many this
// observer has seen since it started.
type QuotaRefusal struct {
	QuotaSource
	Class string
	At    time.Time
	Count int64
}

// QuotaSnapshot is what the observer holds. Sources lists every source an answer was observed
// under, refused or not, so a reader can serve a source's refusal count at 0 before its first
// refusal; Gaps counts each source's answers whose body the refusal rule needed and could not
// read whole.
type QuotaSnapshot struct {
	Windows  []QuotaWindow
	Refusals []QuotaRefusal
	Overflow []QuotaSource
	Sources  []QuotaSource
	Gaps     []QuotaGap
}

// QuotaGap is how many of one source's answers the observer has written QuotaInspectionGapMsg
// for since it started.
type QuotaGap struct {
	QuotaSource
	Count int64
}

type QuotaObserver struct {
	mu       sync.Mutex
	now      func() time.Time
	log      *slog.Logger
	windows  map[QuotaSource]*quotaWindows
	refusals map[quotaRefusalKey]quotaRefusalTally
	sources  map[QuotaSource]struct{}
	gaps     map[QuotaSource]int64
	// seen is the set of hours each source was seen in that it wrote QuotaSeenMsg for, and
	// seenNewest the latest of those hours: an answer is stamped at its headers' arrival and
	// observed once its body is read, so an hour's answers can arrive after the next hour's.
	seen       map[quotaSeenKey]struct{}
	seenNewest int64
}

// quotaSeenHours is how many hours back from the latest one seen the observer keeps each source's
// hours, far beyond the longest a call waits for its answer. An answer stamped earlier writes no
// QuotaSeenMsg, since the observer no longer knows whether it wrote one for that hour.
const quotaSeenHours = 24

type quotaSeenKey struct {
	QuotaSource
	hour int64
}

type quotaWindows struct {
	slots         [quotaSlots]quotaPeak
	overflowUntil time.Time
}

type quotaPeak struct {
	Bucket
	remaining        int
	utilization      float64
	observed, latest time.Time
}

func (p *quotaPeak) record(bucket Bucket, remaining int, at time.Time) {
	p.Bucket, p.remaining, p.observed = bucket, remaining, at
	p.utilization = float64(bucket.Used) / float64(bucket.Limit)
}

type quotaRefusalKey struct {
	QuotaSource
	class string
}

type quotaRefusalTally struct {
	at    time.Time
	count int64
}

func NewQuotaObserver(log *slog.Logger, now func() time.Time) *QuotaObserver {
	if now == nil {
		now = time.Now
	}
	return &QuotaObserver{now: now, log: log, windows: make(map[QuotaSource]*quotaWindows),
		refusals: make(map[quotaRefusalKey]quotaRefusalTally), sources: make(map[QuotaSource]struct{}),
		gaps: make(map[QuotaSource]int64), seen: make(map[quotaSeenKey]struct{}), seenNewest: math.MinInt64}
}

// know notes that source was seen at at, and writes QuotaSeenMsg for the first answer of each
// source in each hour, whatever order the hours' answers arrive in.
func (q *QuotaObserver) know(source QuotaSource, at time.Time) {
	hour := at.Unix() / 3600
	key := quotaSeenKey{source, hour}
	q.mu.Lock()
	q.sources[source] = struct{}{}
	_, known := q.seen[key]
	first := !known && hour+quotaSeenHours > q.seenNewest
	if first {
		q.seen[key] = struct{}{}
		if hour > q.seenNewest {
			q.seenNewest = hour
			for old := range q.seen {
				if old.hour+quotaSeenHours <= hour {
					delete(q.seen, old)
				}
			}
		}
	}
	q.mu.Unlock()
	if !first {
		return
	}
	attrs := credentialAttrs(make([]slog.Attr, 0, 4), source)
	attrs = append(attrs, slog.String("resource", source.Resource), slog.Int64("observed_timestamp_seconds", at.Unix()))
	quotaLog(q.log).LogAttrs(context.Background(), slog.LevelInfo, QuotaSeenMsg, attrs...)
}

func quotaLog(log *slog.Logger) *slog.Logger {
	if log == nil {
		return slog.Default()
	}
	return log
}

func credentialAttrs(attrs []slog.Attr, source QuotaSource) []slog.Attr {
	attrs = append(attrs, slog.String("installation", cmp.Or(source.Installation, UnknownInstallation)))
	if source.App != "" {
		attrs = append(attrs, slog.String("app", source.App))
	}
	return attrs
}

func (c *Counter) EnableQuotaObservation() *QuotaObserver {
	if observer := c.quota.Load(); observer != nil {
		return observer
	}
	observer := NewQuotaObserver(nil, c.now)
	if c.quota.CompareAndSwap(nil, observer) {
		return observer
	}
	return c.quota.Load()
}

func snapshotBody(head []byte, complete bool) io.ReadCloser {
	reader := io.NopCloser(bytes.NewReader(head))
	return &peekedRefusalBody{Reader: reader, Closer: reader, head: head, complete: complete}
}

// ObserveResponse observes one of GitHub's answers to a REST call under installation: the
// window its rate headers report, and a 403's or a 429's refusal by the refusal rule
// (ReadAnswer), or a 401's or a non-rate 403's refusal of no rate.
func (q *QuotaObserver) ObserveResponse(installation, path string, response *http.Response) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, path, response, q.now())
	q.know(answer.QuotaSource, answer.At)
	if installationWindow(answer.Installation) && !answer.Reset.IsZero() {
		q.storeWindow(answer.QuotaSource, Bucket{Used: answer.Used, Limit: answer.Limit, Reset: answer.Reset}, answer.Remaining, answer.At)
	}
	if isRuleRefusalStatus(answer.Status) {
		readRefusal(response, false, q.recorder(answer, response.Header))
	}
}

// isRuleRefusalStatus is whether the refusal rule reads an answer of status as a refusal it may
// write: a 403's, a 422's or a 429's, for a rate (a 403 unless its body names a non-rate message, a
// 422 only on the rate evidence a 403 is read by), and a 401's, for no rate. It is the rule's one
// status predicate: each transport that hands GitHub's answers to the rule (the counter's, the
// quota observer, LogRefusal, ReadBody) asks it, and none keeps a list of its own.
func isRuleRefusalStatus(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusUnprocessableEntity ||
		status == http.StatusTooManyRequests
}

func (q *QuotaObserver) recorder(answer QuotaResponse, header http.Header) func(ruleReading) {
	return func(result ruleReading) {
		answer.Kind, answer.NonRate = result.kind, result.nonRate
		if result.kind != NoLimit || result.nonRate != "" {
			answer.RequestID = quotaRequestID(header)
		}
		q.recordObservation(answer, result.inspected)
	}
}

// ObserveHTTPQuotaResponse reads one answer for the old Legion daemon's GitHub relay
// (packages/daemon), its only caller, by the classification that daemon keeps until it is
// deleted. Every other process reads answers by the refusal rule (ReadAnswer, LogRefusal,
// QuotaObserver).
func ObserveHTTPQuotaResponse(installation, path string, response *http.Response, at time.Time, observe func(QuotaResponse, bool)) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, path, response, at)
	status := response.StatusCode
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		observe(answer, true)
		return
	}
	observeHTTPQuotaBody(response, answer, false, observe)
}

type quotaBodySnapshotter interface {
	QuotaBodySnapshot() (body []byte, complete bool)
}

func observeHTTPQuotaBody(response *http.Response, answer QuotaResponse, graphQL bool, observe func(QuotaResponse, bool)) {
	kind := quotaLimitFromHeaders(answer.Status, response.Header)
	requestID := quotaRequestID(response.Header)
	if kind != NoLimit {
		answer.Kind, answer.RequestID = kind, requestID
	}
	if response.Body == http.NoBody || !graphQL && !refusalNeedsBody(response.StatusCode, response.Header) {
		observe(answer, true)
		return
	}
	compressed, supported := quotaBodyEncoding(response.Header)
	if response.Body == nil || !supported {
		observe(answer, false)
		return
	}
	finish := func(result quotaBodyResult) {
		observed := answer
		if result.kind != NoLimit {
			observed.Kind, observed.RequestID = result.kind, requestID
		}
		observe(observed, result.inspected)
	}
	if buffered, ok := response.Body.(quotaBodySnapshotter); ok {
		body, complete := buffered.QuotaBodySnapshot()
		switch {
		case !complete || len(body) > limitPeek:
			finish(quotaBodyResult{kind, false})
		case compressed:
			finish(readHTTPQuota(bytes.NewReader(body), true, kind, graphQL))
		default:
			finish(classifyHTTPQuotaBody(kind, body, graphQL))
		}
		return
	}
	observeQuotaBody(response, func(reader io.Reader) quotaBodyResult {
		return readHTTPQuota(reader, compressed, kind, graphQL)
	}, finish)
}

func readHTTPQuota(reader io.Reader, compressed bool, kind LimitKind, graphQL bool) quotaBodyResult {
	wire := &io.LimitedReader{R: reader, N: limitPeek + 1}
	reader = wire
	if compressed {
		gz, err := gzip.NewReader(wire)
		if err != nil {
			return quotaBodyResult{kind, false}
		}
		defer gz.Close()
		reader = gz
	}
	body, err := io.ReadAll(io.LimitReader(reader, limitPeek+1))
	if err != nil || wire.N == 0 || len(body) > limitPeek {
		return quotaBodyResult{kind, false}
	}
	return classifyHTTPQuotaBody(kind, body, graphQL)
}

func classifyHTTPQuotaBody(kind LimitKind, body []byte, graphQL bool) quotaBodyResult {
	if graphQL {
		return classifyGraphQLQuotaFailure(kind, body)
	}
	var reply struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &reply); err != nil || reply.Message == "" {
		return quotaBodyResult{kind, false}
	}
	return quotaBodyResult{quotaKindFromMessage(kind, reply.Message), true}
}

func quotaKindFromMessage(kind LimitKind, message string) LimitKind {
	if isSecondaryRefusalMessage(message) ||
		kind == NoLimit && hasRefusalPrefix(message, "API rate limit exceeded") {
		return SecondaryLimit
	}
	return kind
}

func quotaResponseHeaders(installation, path string, response *http.Response, at time.Time) QuotaResponse {
	header := response.Header
	answer := QuotaResponse{QuotaSource: quotaSource(installation, header.Get("X-RateLimit-Resource")), At: at, Status: response.StatusCode}
	if answer.Resource != "unknown" && !rateLimitPaths[path] {
		bucket := answerBucket(header)
		if remaining, ok := quotaRemaining(bucket, header, at); ok {
			answer.Used, answer.Limit, answer.Reset, answer.Remaining = bucket.Used, bucket.Limit, bucket.Reset, remaining
		}
	}
	return answer
}

func quotaSource(installation, resource string) QuotaSource {
	if !wholeID(strings.TrimPrefix(installation, AppKey(""))) {
		installation = ""
	}
	switch resource {
	case Core, GraphQL, "search", "code_search", "integration_manifest", "source_import",
		"code_scanning_upload", "code_scanning_autofix", "actions_runner_registration", "scim",
		"dependency_snapshots", "audit_log", "audit_log_streaming":
	default:
		resource = "unknown"
	}
	return QuotaSource{Installation: installation, Resource: resource}
}

func wholeID(id string) bool {
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil && id[0] != '0'
}

func answerBucket(header http.Header) Bucket {
	reset, _ := epoch(header.Get("X-RateLimit-Reset"))
	limit, _ := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	used, err := strconv.Atoi(header.Get("X-RateLimit-Used"))
	if err != nil {
		used = -1
	}
	return Bucket{Used: used, Limit: limit, Reset: reset}
}

func (q *QuotaObserver) observeWindow(source QuotaSource, bucket Bucket, header http.Header, at time.Time) {
	if !installationWindow(source.Installation) || source.Resource == "unknown" {
		return
	}
	if remaining, ok := quotaRemaining(bucket, header, at); ok {
		q.storeWindow(source, bucket, remaining, at)
	}
}

func installationWindow(installation string) bool {
	return installation != "" && !strings.HasPrefix(installation, AppKey(""))
}

func quotaRemaining(bucket Bucket, header http.Header, at time.Time) (int, bool) {
	if bucket.Limit <= 0 || bucket.Used < 0 || bucket.Reset.IsZero() || !at.Before(bucket.Reset.Add(quotaGrace)) {
		return 0, false
	}
	remaining, err := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	return remaining, err == nil && remaining >= 0 && remaining <= bucket.Limit
}

func (q *QuotaObserver) storeWindow(source QuotaSource, bucket Bucket, remaining int, at time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	w := q.windows[source]
	if w == nil {
		if bucket.Used == 0 {
			return
		}
		w = &quotaWindows{}
		q.windows[source] = w
	}
	free := -1
	for i := range w.slots {
		slot := &w.slots[i]
		if slot.Reset.Equal(bucket.Reset) {
			if higherQuota(bucket, slot.Bucket) {
				slot.record(bucket, remaining, at)
			}
			if at.After(slot.latest) {
				slot.latest = at
			}
			return
		}
		if free < 0 && (slot.Reset.IsZero() || !at.Before(slot.Reset.Add(quotaGrace))) {
			free = i
		}
	}
	if bucket.Used == 0 {
		return
	}
	if free < 0 {
		until := bucket.Reset.Add(quotaGrace)
		if later := at.Add(quotaGrace); later.After(until) {
			until = later
		}
		if until.After(w.overflowUntil) {
			w.overflowUntil = until
		}
		return
	}
	slot := &w.slots[free]
	slot.record(bucket, remaining, at)
	slot.latest = at
}

func higherQuota(a, b Bucket) bool {
	leftHigh, left := bits.Mul64(uint64(a.Used), uint64(b.Limit))
	rightHigh, right := bits.Mul64(uint64(b.Used), uint64(a.Limit))
	return leftHigh > rightHigh || leftHigh == rightHigh && left > right
}

func (q *QuotaObserver) Snapshot() QuotaSnapshot {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	var snapshot QuotaSnapshot
	for source, windows := range q.windows {
		incomplete := now.Before(windows.overflowUntil)
		if incomplete {
			snapshot.Overflow = append(snapshot.Overflow, source)
		}
		live := false
		for i, peak := range windows.slots {
			if peak.Reset.IsZero() || !now.Before(peak.Reset.Add(quotaGrace)) {
				continue
			}
			live = true
			snapshot.Windows = append(snapshot.Windows, QuotaWindow{
				QuotaSource: source, Slot: i, Used: peak.Used, Remaining: peak.remaining, Limit: peak.Limit,
				Utilization: peak.utilization,
				Reset:       peak.Reset, ObservedAt: peak.observed, LatestAt: peak.latest,
			})
		}
		if !live && !incomplete {
			delete(q.windows, source)
		}
	}
	for key, tally := range q.refusals {
		snapshot.Refusals = append(snapshot.Refusals, QuotaRefusal{key.QuotaSource, key.class, tally.at, tally.count})
	}
	for source := range q.sources {
		snapshot.Sources = append(snapshot.Sources, source)
	}
	for source, count := range q.gaps {
		snapshot.Gaps = append(snapshot.Gaps, QuotaGap{source, count})
	}
	return snapshot
}

func refusalNeedsBody(status int, header http.Header) bool {
	return status == http.StatusForbidden || (status == http.StatusTooManyRequests && header.Get("X-RateLimit-Remaining") == "0")
}

// classifyRefusal is the limit the counter holds an installation for after a refusal. It reads a
// 422 as a 403 of the same headers and body, since the refusal rule reads a 422 by a 403's rate
// evidence: a secondary 422 holds the installation as a secondary 403 does.
func classifyRefusal(response *http.Response) LimitKind {
	status := response.StatusCode
	if status == http.StatusUnprocessableEntity {
		status = http.StatusForbidden
	}
	var body []byte
	if compressed, supported := quotaBodyEncoding(response.Header); !compressed && supported && refusalNeedsBody(status, response.Header) {
		body = peekBody(response)
	}
	return limitWithRefusalWording(status, limitFromHeaders(status, response.Header), body)
}

func quotaRequestID(header http.Header) string {
	if id := header.Get("X-GitHub-Request-Id"); safeQuotaRequestID(id) {
		return id
	}
	return ""
}

func isGraphQLRequest(request *http.Request) bool {
	return request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/graphql")
}

func (q *QuotaObserver) observeCounterRefusal(request *http.Request, response *http.Response, source QuotaSource, at time.Time) {
	isGraphQL := isGraphQLRequest(request)
	if isGraphQL && source.Resource == "unknown" {
		source.Resource = GraphQL
	}
	q.know(source, at)
	answer := QuotaResponse{QuotaSource: source, At: at, Status: response.StatusCode}
	switch {
	case isRuleRefusalStatus(response.StatusCode):
		readRefusal(response, isGraphQL, q.recorder(answer, response.Header))
	case response.StatusCode == http.StatusOK && isGraphQL:
		capture, _ := request.Context().Value(graphQLReceiptKey{}).(*graphQLReceipt)
		compressed, supported := quotaBodyEncoding(response.Header)
		if capture == nil || !capture.bufferedQuota || compressed || !supported {
			readRefusal(response, true, q.recorder(answer, response.Header))
			return
		}
		answer.RequestID = quotaRequestID(response.Header)
		capture.mu.Lock()
		capture.quota = graphQLQuotaAnswer{q, answer, response.Header}
		capture.mu.Unlock()
	}
}

func (q *QuotaObserver) recordObservation(answer QuotaResponse, inspected bool) {
	class := answer.Kind.RefusalClass()
	q.mu.Lock()
	q.sources[answer.QuotaSource] = struct{}{}
	if class != "" {
		key := quotaRefusalKey{answer.QuotaSource, class}
		tally := q.refusals[key]
		tally.count++
		if answer.At.After(tally.at) {
			tally.at = answer.At
		}
		q.refusals[key] = tally
	}
	if !inspected {
		q.gaps[answer.QuotaSource]++
	}
	q.mu.Unlock()
	logObservation(q.log, answer, inspected)
}

// LogRefusal writes the lines the quota observer writes for an answer GitHub gave with a 401, a
// 403, a 422 or a 429, in a process that keeps no observer, such as the secrets broker for its own
// calls and the App operations it relays: QuotaRefusalMsg for a refusal by the refusal rule
// (ReadAnswer), of class primary, secondary or unclassified, QuotaNonRateRefusalMsg for a refusal
// of no rate (a 401, a 403 of a non-rate message), and QuotaInspectionGapMsg for a body it could
// not read whole. A 422 that names no rate limit (a validation failure) writes none of them.
// installation is as ObserveResponse takes it, app is the App the credential belongs to (empty
// where the caller cannot name it), and body holds the body's first bytes, all of them when
// complete: an answer whose body is not complete is read from its headers alone.
func LogRefusal(log *slog.Logger, installation, app, path string, status int, header http.Header, body []byte, complete bool, at time.Time) {
	if !isRuleRefusalStatus(status) {
		return
	}
	response := &http.Response{StatusCode: status, Header: header, Body: snapshotBody(body, complete)}
	answer := quotaResponseHeaders(installation, path, response, at)
	answer.App = app
	readRefusal(response, false, func(result ruleReading) {
		answer.Kind, answer.NonRate = result.kind, result.nonRate
		if result.kind != NoLimit || result.nonRate != "" {
			answer.RequestID = quotaRequestID(header)
		}
		logObservation(log, answer, result.inspected)
	})
}

func logObservation(log *slog.Logger, answer QuotaResponse, inspected bool) {
	log = quotaLog(log)
	if class := answer.Kind.RefusalClass(); class != "" {
		attrs := make([]slog.Attr, 0, 6)
		attrs = append(attrs, slog.String("resource", answer.Resource), slog.String("class", class),
			slog.Int64("observed_timestamp_seconds", answer.At.Unix()))
		attrs = credentialAttrs(attrs, answer.QuotaSource)
		if answer.RequestID != "" {
			attrs = append(attrs, slog.String("request_id", answer.RequestID))
		}
		log.LogAttrs(context.Background(), slog.LevelWarn, QuotaRefusalMsg, attrs...)
	}
	if answer.NonRate != "" {
		attrs := make([]slog.Attr, 0, 7)
		attrs = append(attrs, slog.String("resource", answer.Resource), slog.String("kind", answer.NonRate),
			slog.Int("status", answer.Status), slog.Int64("observed_timestamp_seconds", answer.At.Unix()))
		attrs = credentialAttrs(attrs, answer.QuotaSource)
		if answer.RequestID != "" {
			attrs = append(attrs, slog.String("request_id", answer.RequestID))
		}
		log.LogAttrs(context.Background(), slog.LevelWarn, QuotaNonRateRefusalMsg, attrs...)
	}
	if !inspected {
		attrs := credentialAttrs(make([]slog.Attr, 0, 5), answer.QuotaSource)
		attrs = append(attrs, slog.String("resource", answer.Resource), slog.Int("status", answer.Status),
			slog.Int64("observed_timestamp_seconds", answer.At.Unix()))
		log.LogAttrs(context.Background(), slog.LevelWarn, QuotaInspectionGapMsg, attrs...)
	}
}

func safeQuotaRequestID(id string) bool {
	if len(id) < 7 || len(id) > 64 {
		return false
	}
	colons, empty := 0, true
	for i := range len(id) {
		c := id[i]
		switch {
		case c == ':' && !empty:
			colons++
			empty = true
		case '0' <= c && c <= '9', 'A' <= c && c <= 'F', 'a' <= c && c <= 'f':
			empty = false
		default:
			return false
		}
	}
	return !empty && colons >= 3 && colons <= 4
}

type graphQLQuotaAnswer struct {
	observer *QuotaObserver
	answer   QuotaResponse
	header   http.Header
}

func (r graphQLQuotaAnswer) finishBuffered(body []byte, complete bool) {
	if r.observer == nil {
		return
	}
	var result quotaBodyResult
	if complete {
		read, inspected := readGraphQLRule(bytes.NewReader(body), false)
		result = quotaBodyResult{ruleKind(http.StatusOK, r.header, read), inspected}
	}
	r.answer.Kind = result.kind
	r.observer.recordObservation(r.answer, result.inspected)
}

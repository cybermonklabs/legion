package githubrate

import (
	"bytes"
	"compress/gzip"
	"context"
	json "encoding/json/v2"
	"io"
	"log/slog"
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

	// QuotaRefusalMsg identifies an actual upstream refusal, not a local hold.
	QuotaRefusalMsg = "github_quota_refusal"
	// QuotaInspectionGapMsg identifies an upstream body that could not be classified.
	QuotaInspectionGapMsg = "github_quota_inspection_gap"
)

// QuotaSource names the installation and the GitHub resource it spends. A refusal can have
// no installation or an unknown resource. Neither supplies a budget window.
type QuotaSource struct {
	Installation, Resource string
}

// QuotaResponse is the allowlisted observation of one upstream response. A zero Reset means
// there was no usable budget tuple. A refusal can be recorded without a tuple or installation.
type QuotaResponse struct {
	QuotaSource
	At                     time.Time
	Status                 int
	Used, Remaining, Limit int
	Reset                  time.Time
	Kind                   LimitKind
	RequestID              string
}

// QuotaWindow pairs one reset's highest observed fraction with the response that supplied it.
// LatestAt can advance without changing the peak tuple or its ObservedAt.
type QuotaWindow struct {
	QuotaSource
	Slot                   int
	Used, Remaining, Limit int
	Utilization            float64
	Reset, ObservedAt      time.Time
	LatestAt               time.Time
}

// QuotaRefusal is the latest actual GitHub refusal for a source and class.
type QuotaRefusal struct {
	QuotaSource
	Class string
	At    time.Time
}

// QuotaSnapshot is a copy for one scrape. Overflow names sources whose retained windows do not
// cover every observed reset. Refusals are independent of window slots and do not expire with them.
type QuotaSnapshot struct {
	Windows  []QuotaWindow
	Refusals []QuotaRefusal
	Overflow []QuotaSource
}

// QuotaObserver holds a bounded set of reset windows per installation and resource. It does not
// control traffic, retain credentials, or make requests.
type QuotaObserver struct {
	mu       sync.Mutex
	now      func() time.Time
	log      *slog.Logger
	windows  map[QuotaSource]*quotaWindows
	refusals map[quotaRefusalKey]time.Time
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

// NewQuotaObserver makes an empty observer. Nil log and now use the default logger and real clock.
func NewQuotaObserver(log *slog.Logger, now func() time.Time) *QuotaObserver {
	if now == nil {
		now = time.Now
	}
	return &QuotaObserver{now: now, log: log, windows: make(map[QuotaSource]*quotaWindows), refusals: make(map[quotaRefusalKey]time.Time)}
}

// EnableQuotaObservation makes the Counter's transports observe quota responses. Call it before
// sending traffic. Observing does not depend on whether the native receipt stream is enabled.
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

// ObserveResponse observes a trusted upstream response, before any cache or status translation.
// The caller must read and close the body as usual. Never pass a cache replay or local refusal.
func (q *QuotaObserver) ObserveResponse(installation, path string, response *http.Response) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, path, response, q.now())
	if answer.Installation != "" && !answer.Reset.IsZero() {
		q.storeWindow(answer.QuotaSource, Bucket{Used: answer.Used, Limit: answer.Limit, Reset: answer.Reset}, answer.Remaining, answer.At)
	}
	if isRefusalStatus(answer.Status) {
		observeHTTPQuotaBody(response, answer, false, q.recordObservation)
	}
}

// ObserveHTTPQuotaResponse reports quota from a real upstream response without reading ahead.
// It classifies only a complete refusal message. The caller must close the body.
func ObserveHTTPQuotaResponse(installation, path string, response *http.Response, at time.Time, observe func(QuotaResponse, bool)) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, path, response, at)
	status := response.StatusCode
	if !isRefusalStatus(status) {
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
	if response.Body == http.NoBody || !graphQL && !refusalNeedsBody(response) {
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
		// GitHub's message may span members. Bound both input and decoded bytes.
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
	if installation != "" {
		// The canonical decimal installation ID is the only credential-related label allowed.
		if _, err := strconv.ParseUint(installation, 10, 64); err != nil || installation[0] == '0' {
			installation = ""
		}
	}
	switch resource {
	case Core, GraphQL, "search", "code_search", "integration_manifest", "source_import",
		"code_scanning_upload", "code_scanning_autofix", "actions_runner_registration", "scim",
		"dependency_snapshots", "audit_log", "audit_log_streaming":
	default:
		resource = "unknown"
	}
	return QuotaSource{installation, resource}
}

func answerBucket(header http.Header) Bucket {
	reset, _ := epoch(header.Get("X-RateLimit-Reset"))
	limit, _ := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	used, err := strconv.Atoi(header.Get("X-RateLimit-Used"))
	if err != nil {
		used = -1 // An absent used header is not GitHub's explicit idle answer.
	}
	return Bucket{Used: used, Limit: limit, Reset: reset}
}

func (q *QuotaObserver) observeWindow(source QuotaSource, bucket Bucket, header http.Header, at time.Time) {
	if source.Installation == "" || source.Resource == "unknown" {
		return
	}
	if remaining, ok := quotaRemaining(bucket, header, at); ok {
		q.storeWindow(source, bucket, remaining, at)
	}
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
	// GitHub's idle replies report a moving reset without spend. They open no window.
	if bucket.Used == 0 {
		return
	}
	if free < 0 {
		// A scrape cannot recover the dropped peak, even if a later answer fits a slot.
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

// Compare exact fractions without overflowing on large headers.
func higherQuota(a, b Bucket) bool {
	leftHigh, left := bits.Mul64(uint64(a.Used), uint64(b.Limit))
	rightHigh, right := bits.Mul64(uint64(b.Used), uint64(a.Limit))
	return leftHigh > rightHigh || leftHigh == rightHigh && left > right
}

// Snapshot returns one scrape's complete view without holding the lock during rendering.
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
	for key, at := range q.refusals {
		snapshot.Refusals = append(snapshot.Refusals, QuotaRefusal{key.QuotaSource, key.class, at})
	}
	return snapshot
}

func isRefusalStatus(status int) bool {
	return status == http.StatusForbidden || status == http.StatusTooManyRequests
}

// A 429 with no evidence of an exhausted primary budget is secondary without its body.
func refusalNeedsBody(response *http.Response) bool {
	return response.StatusCode == http.StatusForbidden ||
		(response.StatusCode == http.StatusTooManyRequests && response.Header.Get("X-RateLimit-Remaining") == "0")
}

func classifyRefusal(response *http.Response) LimitKind {
	var body []byte
	// An explicitly encoded body is still on the wire. The legacy hold inspects only text
	// the HTTP transport already decoded; even gzip can contain the literal refusal wording.
	if compressed, supported := quotaBodyEncoding(response.Header); !compressed && supported && refusalNeedsBody(response) {
		body = peekBody(response)
	}
	return limitWithRefusalWording(response.StatusCode, limitFromHeaders(response.StatusCode, response.Header), body)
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
	var capture *graphQLReceipt
	if isGraphQL && (response.StatusCode == http.StatusOK || isRefusalStatus(response.StatusCode)) {
		capture, _ = request.Context().Value(graphQLReceiptKey{}).(*graphQLReceipt)
		if capture != nil && !capture.bufferedQuota {
			// This caller already classifies the provider's envelope for pacing. Retain the
			// HTTP fallback so that the completion hook can record exactly one refusal class.
			kind := NoLimit
			if isRefusalStatus(response.StatusCode) {
				kind = classifyRefusal(response)
			}
			capture.mu.Lock()
			capture.quota = graphQLQuotaAnswer{q, QuotaResponse{
				QuotaSource: source, At: at, Status: response.StatusCode, Kind: kind, RequestID: quotaRequestID(response.Header),
			}}
			capture.mu.Unlock()
			return
		}
	}
	switch {
	case isRefusalStatus(response.StatusCode):
		answer := QuotaResponse{QuotaSource: source, At: at, Status: response.StatusCode}
		observeHTTPQuotaBody(response, answer, isGraphQL, q.recordObservation)
	case response.StatusCode == http.StatusOK && isGraphQL:
		compressed, supported := quotaBodyEncoding(response.Header)
		if capture == nil || compressed || !supported {
			ObserveGraphQLQuotaResponse(source.Installation, response, at, q.recordObservation)
			return
		}
		capture.mu.Lock()
		capture.quota = graphQLQuotaAnswer{q, QuotaResponse{
			QuotaSource: source, At: at, Status: response.StatusCode, RequestID: quotaRequestID(response.Header),
		}}
		capture.mu.Unlock()
	}
}

func (q *QuotaObserver) recordObservation(answer QuotaResponse, inspected bool) {
	q.recordRefusal(answer.QuotaSource, answer.Kind, answer.At, answer.RequestID)
	if inspected {
		return
	}
	log := q.log
	if log == nil {
		log = slog.Default()
	}
	log.Warn(QuotaInspectionGapMsg, "installation", answer.Installation, "resource", answer.Resource,
		"status", answer.Status, "observed_timestamp_seconds", answer.At.Unix())
}

func (q *QuotaObserver) recordRefusal(source QuotaSource, kind LimitKind, at time.Time, requestID string) {
	class := kind.RefusalClass()
	if class == "" {
		return
	}
	key := quotaRefusalKey{source, class}
	q.mu.Lock()
	if at.After(q.refusals[key]) {
		q.refusals[key] = at
	}
	q.mu.Unlock()

	log := q.log
	if log == nil {
		log = slog.Default()
	}
	attrs := make([]slog.Attr, 0, 5)
	attrs = append(attrs, slog.String("resource", source.Resource), slog.String("class", class),
		slog.Int64("observed_timestamp_seconds", at.Unix()))
	if source.Installation != "" {
		attrs = append(attrs, slog.String("installation", source.Installation))
	}
	if requestID != "" {
		attrs = append(attrs, slog.String("request_id", requestID))
	}
	log.LogAttrs(context.Background(), slog.LevelWarn, QuotaRefusalMsg, attrs...)
}

// Only admit the colon-separated hexadecimal shape GitHub uses, never an arbitrary header value.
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

// graphQLQuotaAnswer keeps the response identity until the caller finishes its existing body read.
type graphQLQuotaAnswer struct {
	observer *QuotaObserver
	answer   QuotaResponse
}

func (r graphQLQuotaAnswer) finishClassified(kind LimitKind) {
	if r.observer == nil {
		return
	}
	if kind == NoLimit {
		kind = r.answer.Kind
	}
	r.observer.recordRefusal(r.answer.QuotaSource, kind, r.answer.At, r.answer.RequestID)
}

func (r graphQLQuotaAnswer) finishBuffered(body []byte, complete bool) {
	if r.observer == nil {
		return
	}
	var result quotaBodyResult
	if complete {
		result = readGraphQLQuota(bytes.NewReader(body), false)
	}
	r.answer.Kind = result.kind
	r.observer.recordObservation(r.answer, result.inspected)
}

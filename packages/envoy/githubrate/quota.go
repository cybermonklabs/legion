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

	QuotaRefusalMsg       = "github_quota_refusal"
	QuotaInspectionGapMsg = "github_quota_inspection_gap"
)

type QuotaSource struct {
	Installation, Resource string
}

type QuotaResponse struct {
	QuotaSource
	At                     time.Time
	Status                 int
	Used, Remaining, Limit int
	Reset                  time.Time
	Kind                   LimitKind
	RequestID              string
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
// refusal.
type QuotaSnapshot struct {
	Windows  []QuotaWindow
	Refusals []QuotaRefusal
	Overflow []QuotaSource
	Sources  []QuotaSource
}

type QuotaObserver struct {
	mu       sync.Mutex
	now      func() time.Time
	log      *slog.Logger
	windows  map[QuotaSource]*quotaWindows
	refusals map[quotaRefusalKey]quotaRefusalTally
	sources  map[QuotaSource]struct{}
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
		refusals: make(map[quotaRefusalKey]quotaRefusalTally), sources: make(map[QuotaSource]struct{})}
}

func (q *QuotaObserver) know(source QuotaSource) {
	q.mu.Lock()
	q.sources[source] = struct{}{}
	q.mu.Unlock()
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

// ObserveAppAnswer observes GitHub's answer to a call another process made for the App appID with
// its JSON Web Token, such as an App operation the secrets broker relays, as the counter observes
// a call of its own: under the App's key (AppKey), the body read whole for a refusal's class. A
// nil counter, or one before EnableQuotaObservation, observes nothing.
func (c *Counter) ObserveAppAnswer(appID, path string, status int, header http.Header, body []byte) {
	if c == nil {
		return
	}
	quota := c.quota.Load()
	if quota == nil {
		return
	}
	quota.ObserveResponse(AppKey(appID), path, &http.Response{StatusCode: status, Header: header, Body: snapshotBody(body, true)})
}

// ClassifyAnswer reads one of GitHub's answers as the quota observer reads it: the rate limit a
// 403 or 429 refuses for, or that the errors of a GraphQL query's 200 name, from the headers and
// the body, of which head holds the first bytes, and all of them when complete. It is NoLimit for
// every other answer, and for a 200 whose body head does not hold whole.
func ClassifyAnswer(status int, header http.Header, head []byte, complete, graphQL bool) LimitKind {
	if isRefusalStatus(status) {
		var kind LimitKind
		response := &http.Response{StatusCode: status, Header: header, Body: snapshotBody(head, complete)}
		observeHTTPQuotaBody(response, QuotaResponse{Status: status}, graphQL, func(answer QuotaResponse, _ bool) { kind = answer.Kind })
		return kind
	}
	compressed, supported := quotaBodyEncoding(header)
	if status != http.StatusOK || !graphQL || !complete || !supported {
		return NoLimit
	}
	return readGraphQLQuota(bytes.NewReader(head), compressed).kind
}

func snapshotBody(head []byte, complete bool) io.ReadCloser {
	reader := io.NopCloser(bytes.NewReader(head))
	return &peekedRefusalBody{Reader: reader, Closer: reader, head: head, complete: complete}
}

func (q *QuotaObserver) ObserveResponse(installation, path string, response *http.Response) {
	if response == nil || response.StatusCode == http.StatusNotModified {
		return
	}
	answer := quotaResponseHeaders(installation, path, response, q.now())
	q.know(answer.QuotaSource)
	if installationWindow(answer.Installation) && !answer.Reset.IsZero() {
		q.storeWindow(answer.QuotaSource, Bucket{Used: answer.Used, Limit: answer.Limit, Reset: answer.Reset}, answer.Remaining, answer.At)
	}
	if isRefusalStatus(answer.Status) {
		observeHTTPQuotaBody(response, answer, false, q.recordObservation)
	}
}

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
	return QuotaSource{installation, resource}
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
	return snapshot
}

func isRefusalStatus(status int) bool {
	return status == http.StatusForbidden || status == http.StatusTooManyRequests
}

func refusalNeedsBody(response *http.Response) bool {
	return response.StatusCode == http.StatusForbidden ||
		(response.StatusCode == http.StatusTooManyRequests && response.Header.Get("X-RateLimit-Remaining") == "0")
}

func classifyRefusal(response *http.Response) LimitKind {
	var body []byte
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
	q.know(source)
	switch {
	case isRefusalStatus(response.StatusCode):
		answer := QuotaResponse{QuotaSource: source, At: at, Status: response.StatusCode}
		observeHTTPQuotaBody(response, answer, isGraphQL, q.recordObservation)
	case response.StatusCode == http.StatusOK && isGraphQL:
		capture, _ := request.Context().Value(graphQLReceiptKey{}).(*graphQLReceipt)
		compressed, supported := quotaBodyEncoding(response.Header)
		if capture == nil || !capture.bufferedQuota || compressed || !supported {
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
	if class := answer.Kind.RefusalClass(); class != "" {
		key := quotaRefusalKey{answer.QuotaSource, class}
		q.mu.Lock()
		tally := q.refusals[key]
		tally.count++
		if answer.At.After(tally.at) {
			tally.at = answer.At
		}
		q.refusals[key] = tally
		q.sources[answer.QuotaSource] = struct{}{}
		q.mu.Unlock()
	}
	logObservation(q.log, answer, inspected)
}

// LogRefusal writes the lines the quota observer writes for an answer GitHub refused with a 403 or
// a 429, QuotaRefusalMsg for a rate limit and QuotaInspectionGapMsg for a body it could not read,
// in a process that keeps no observer, such as the secrets broker for its own calls. installation
// is as ObserveResponse takes it, and body holds the body's first bytes, all of them when
// complete: an answer whose body is not complete is read from its headers alone.
func LogRefusal(log *slog.Logger, installation, path string, status int, header http.Header, body []byte, complete bool, at time.Time) {
	if !isRefusalStatus(status) {
		return
	}
	response := &http.Response{StatusCode: status, Header: header, Body: snapshotBody(body, complete)}
	observeHTTPQuotaBody(response, quotaResponseHeaders(installation, path, response, at), false, func(answer QuotaResponse, inspected bool) {
		logObservation(log, answer, inspected)
	})
}

func logObservation(log *slog.Logger, answer QuotaResponse, inspected bool) {
	if log == nil {
		log = slog.Default()
	}
	if class := answer.Kind.RefusalClass(); class != "" {
		attrs := make([]slog.Attr, 0, 5)
		attrs = append(attrs, slog.String("resource", answer.Resource), slog.String("class", class),
			slog.Int64("observed_timestamp_seconds", answer.At.Unix()))
		if answer.Installation != "" {
			attrs = append(attrs, slog.String("installation", answer.Installation))
		}
		if answer.RequestID != "" {
			attrs = append(attrs, slog.String("request_id", answer.RequestID))
		}
		log.LogAttrs(context.Background(), slog.LevelWarn, QuotaRefusalMsg, attrs...)
	}
	if !inspected {
		log.Warn(QuotaInspectionGapMsg, "installation", answer.Installation, "resource", answer.Resource,
			"status", answer.Status, "observed_timestamp_seconds", answer.At.Unix())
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

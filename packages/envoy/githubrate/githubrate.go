package githubrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	Interval    = 10 * time.Minute
	LastMinute  = time.Minute
	BeforeReset = 45 * time.Second
)

const ResetDrift = 5 * time.Minute

const Msg = "github_rate_reading"

const Other = "other"

const (
	Core    = "core"
	GraphQL = "graphql"
)

const None = "none"

const StatusError = "error"

type callerKey struct{}

func WithCaller(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, callerKey{}, kind)
}

func CallerOf(ctx context.Context) string {
	if kind, _ := ctx.Value(callerKey{}).(string); kind != "" {
		return kind
	}
	return Other
}

type withoutCountKey struct{}

func WithoutCounting(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutCountKey{}, true)
}

func Counted(ctx context.Context) bool {
	skip, _ := ctx.Value(withoutCountKey{}).(bool)
	return !skip
}

type appKey struct{}

func WithApp(ctx context.Context, app string) context.Context {
	return context.WithValue(ctx, appKey{}, AppKey(app))
}

type Call struct {
	Installation, Resource, Caller, Method, StatusClass string
	Status                                              int
	Duration                                            time.Duration
	Points                                              int
}

const tokenLife = 2 * time.Hour

var rateLimitPaths = map[string]bool{"/rate_limit": true, "/api/v3/rate_limit": true}

type Counter struct {
	mu               sync.Mutex
	now              func() time.Time
	tokens           map[[sha256.Size]byte]registration
	counts           map[counterKey][]*counted
	resets           map[counterKey][]*resetUsed
	secondary        map[string]time.Time
	routes           map[routeKey]routeWindow
	appJWT           map[string]int
	recorder         atomic.Pointer[func(Call)]
	accumulator      atomic.Pointer[Accumulator]
	installationSeen atomic.Pointer[func(app, installation, account string)]
	secondaryHolds   atomic.Bool
	quota            atomic.Pointer[QuotaObserver]
	receipts         *ReceiptStream
	untagged         untaggedPaths
}

type registration struct {
	installation string
	app          string
	at           time.Time

	credential string
}

func (r registration) installationAt(now time.Time) bool {
	return r.credential == "" && now.Sub(r.at) <= tokenLife
}

func NewCounter() *Counter {
	return NewCounterWithClock(time.Now)
}

func NewCounterWithClock(now func() time.Time) *Counter {
	return &Counter{
		now: now, tokens: map[[sha256.Size]byte]registration{}, counts: map[counterKey][]*counted{},
		resets: map[counterKey][]*resetUsed{}, secondary: map[string]time.Time{}, routes: map[routeKey]routeWindow{}, appJWT: map[string]int{},
	}
}

func (c *Counter) Register(token, installation string) {
	c.RegisterInstallation(token, installation, "")
}

// RegisterInstallation names the installation a token was minted on and the App that minted it,
// so each answer to a call that carries it is counted under that installation and observed under
// both (QuotaSource).
func (c *Counter) RegisterInstallation(token, installation, app string) {
	if token == "" || installation == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.register(hash, registration{installation: installation, app: app, at: now})
}

func (c *Counter) register(hash [sha256.Size]byte, fresh registration) {
	for held, registered := range c.tokens {
		if fresh.at.Sub(registered.at) > tokenLife {
			delete(c.tokens, held)
		}
	}
	c.tokens[hash] = fresh
}

func (c *Counter) SetRecorder(record func(Call)) {
	if record == nil {
		c.recorder.Store(nil)
		return
	}
	c.recorder.Store(&record)
}

func (c *Counter) SetAccumulator(a *Accumulator, holds bool) {
	c.secondaryHolds.Store(holds)
	c.accumulator.Store(a)
}

func (c *Counter) OnInstallation(see func(app, installation, account string)) {
	if see == nil {
		c.installationSeen.Store(nil)
		return
	}
	c.installationSeen.Store(&see)
}

func (c *Counter) SeeInstallation(app, installation, account string) {
	if c == nil {
		return
	}
	if see := c.installationSeen.Load(); see != nil {
		(*see)(app, installation, account)
	}
}

func (c *Counter) Accumulator() *Accumulator {
	return c.accumulator.Load()
}

func (c *Counter) Transport(api string, base http.RoundTripper) http.RoundTripper {
	return c.CountingTransport(api, c.ReceiptTransport(base))
}

func (c *Counter) CountingTransport(api string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return countingTransport{counter: c, base: base, rateLimit: rateLimitPath(api)}
}

func rateLimitPath(api string) string {
	parsed, err := url.Parse(api)
	if err != nil {
		return "/rate_limit"
	}
	return strings.TrimSuffix(parsed.Path, "/") + "/rate_limit"
}

func (c *Counter) ReceiptTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return receiptTransport{counter: c, base: base}
}

type countingTransport struct {
	counter   *Counter
	base      http.RoundTripper
	rateLimit string
}

func (t countingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	counted := Counted(request.Context())
	span := &callSpan{free: request.URL.Path == t.rateLimit, caller: requestCaller(request.Context())}
	if counted {
		span.quota = t.counter.quota.Load()
	}
	request = request.WithContext(context.WithValue(request.Context(), callSpanKey{}, span))
	sent := time.Now()
	response, err := t.base.RoundTrip(request)
	took := time.Since(sent)
	if !span.answered.IsZero() {
		took = span.answered.Sub(span.sent)
	}
	if err != nil {
		if counted && !span.free && !errors.Is(err, errReceiptStreamClosed) {
			t.counter.count(request, nil, took, span, true, NoLimit, digestBearer(request.Header))
		}
		return response, err
	}
	paid := response.StatusCode != http.StatusNotModified && !span.free
	refusal := isRefusalStatus(response.StatusCode)
	if !refusal && (span.free || !counted) {
		return response, nil
	}
	var digest bearerDigest
	if span.quota == nil || response.StatusCode == http.StatusNotModified {
		digest = digestBearer(request.Header)
	} else {
		if span.answered.IsZero() {
			t.counter.captureQuotaArrival(span, request)
		}
		digest = span.quotaDigest
	}
	var kind LimitKind
	if refusal && digest.present {
		var whole bool
		kind, whole = t.counter.noteSecondary(digest.sum, response)
		span.incomplete = span.incomplete || !whole
	}
	if counted && (!span.free || span.quota != nil && refusal) {
		t.counter.count(request, response, took, span, paid, kind, digest)
	}
	return response, nil
}

type callSpan struct {
	caller         string
	sent, answered time.Time
	free           bool
	incomplete     bool
	quota          *QuotaObserver
	quotaAt        time.Time
	quotaDigest    bearerDigest
	installation   string
	app            string
}

type callSpanKey struct{}

func Incomplete(ctx context.Context) {
	if span, _ := ctx.Value(callSpanKey{}).(*callSpan); span != nil {
		span.incomplete = true
	}
}

type receiptTransport struct {
	counter *Counter
	base    http.RoundTripper
}

func (t receiptTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	attempt, err := t.counter.beginNative(request)
	if err != nil {
		return nil, err
	}
	span, _ := request.Context().Value(callSpanKey{}).(*callSpan)
	if span != nil {
		span.sent = time.Now()
	}
	response, err := t.base.RoundTrip(request)
	if span != nil {
		span.answered = time.Now()
		if span.quota != nil && err == nil && response != nil && response.StatusCode != http.StatusNotModified &&
			(!span.free || isRefusalStatus(response.StatusCode)) {
			t.counter.captureQuotaArrival(span, request)
		}
	}
	attempt.answered(request, response, err)
	return response, err
}

func (c *Counter) captureQuotaArrival(span *callSpan, request *http.Request) {
	at := c.now()
	span.quotaAt = at
	span.quotaDigest = digestBearer(request.Header)
	if !span.quotaDigest.present {
		return
	}
	c.mu.Lock()
	held, registered := c.tokens[span.quotaDigest.sum]
	c.mu.Unlock()
	if registered && held.credential == "" && !held.at.After(at) && at.Sub(held.at) <= tokenLife {
		span.installation, span.app = held.installation, held.app
	}
}

const limitPeek = 64 << 10

func (c *Counter) noteSecondary(hash [sha256.Size]byte, response *http.Response) (LimitKind, bool) {
	c.mu.Lock()
	held, registered := c.tokens[hash]
	at := c.now()
	c.mu.Unlock()
	if !registered || !held.installationAt(at) {
		return NoLimit, true
	}
	kind := classifyRefusal(response)
	whole := true
	if refusalNeedsBody(response) && response.Body != nil {
		whole = false
		if body, ok := response.Body.(quotaBodySnapshotter); ok {
			_, whole = body.QuotaBodySnapshot()
		}
	}
	if kind == SecondaryLimit {
		until := at.Add(LimitWait(response.Header, at))
		c.mu.Lock()
		extends := until.After(c.secondary[held.installation])
		if extends {
			c.secondary[held.installation] = until
		}
		c.mu.Unlock()
		if accumulator := c.accumulator.Load(); extends && accumulator != nil && c.secondaryHolds.Load() {
			accumulator.AddHold(held.installation, Hold{
				HoldID: HoldID("installation:"+held.installation, at), ScopeKind: ScopeInstallation, ScopeID: held.installation,
				Stops: StopsAll, StartedAt: at, Until: until, Cause: CauseSecondaryLimit,
				Detail: secondaryDetail(peekBody(response), response.Header.Get("Retry-After")),
			})
		}
	}
	return kind, whole
}

func peekBody(response *http.Response) []byte {
	if body, ok := response.Body.(quotaBodySnapshotter); ok {
		head, _ := body.QuotaBodySnapshot()
		return head
	}
	if response.Body == nil {
		return nil
	}
	head, err := io.ReadAll(io.LimitReader(response.Body, limitPeek+1))
	var rest io.Reader = response.Body
	if err != nil {
		rest = peekReadError{err}
	}
	prefix := head[:min(len(head), limitPeek)]
	if err != nil {
		prefix = nil
	}
	response.Body = &peekedRefusalBody{
		Reader: io.MultiReader(bytes.NewReader(head), rest), Closer: response.Body,
		head: prefix, complete: err == nil && len(head) <= limitPeek,
	}
	return prefix
}

type peekedRefusalBody struct {
	io.Reader
	io.Closer
	head     []byte
	complete bool
}

func (b *peekedRefusalBody) QuotaBodySnapshot() ([]byte, bool) { return b.head, b.complete }

type peekReadError struct{ err error }

func (r peekReadError) Read([]byte) (int, error) { return 0, r.err }

func (c *Counter) SecondaryUntil(installation string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.secondary[installation]
}

func (c *Counter) count(request *http.Request, response *http.Response, took time.Duration, span *callSpan, paid bool, kind LimitKind, digest bearerDigest) {
	ctx := request.Context()
	call := Call{Installation: None, Resource: None, Caller: span.caller, Method: requestMethod(request), StatusClass: StatusError, Duration: took}
	var headers http.Header
	if response != nil {
		headers = response.Header
		call.StatusClass = statusClass(response.StatusCode)
		call.Status = response.StatusCode
	}
	var answer Bucket
	var named routeWindow
	names := false
	if headers != nil {
		if resource := headers.Get("X-RateLimit-Resource"); resource != "" {
			call.Resource = resource
		}
		answer = answerBucket(headers)
	}
	var route string
	if paid && headers != nil && digest.present && !span.incomplete && !isRedirect(response.StatusCode, headers) &&
		(answer.Used > 0 && kind != SecondaryLimit || kind == PrimaryLimit) {
		named.resource, named.reset, names = NamedWindow(headers)
		if names {
			route = routeOf(request)
		}
	}
	app, _ := ctx.Value(appKey{}).(string)
	quotaInstallation, quotaApp := span.installation, span.app
	c.mu.Lock()
	now := c.now()
	held, registered := c.tokens[digest.sum]
	switch {
	case digest.present && registered && held.installationAt(now):
		call.Installation = held.installation
		if paid && headers != nil && call.Resource != None {
			call.Points = c.countWindow(held.installation, call.Resource, call.Caller, answer, now)
		}
		if names {
			c.noteRoute(routeKey{installation: held.installation, route: route}, named)
		}
	case app != "":
		call.Installation = app
		if quotaInstallation == "" {
			quotaInstallation, quotaApp = app, strings.TrimPrefix(app, AppKey(""))
		}
		if paid && headers != nil {
			c.appJWT[call.Caller]++
		}
	}
	c.mu.Unlock()
	var source QuotaSource
	observe := span.quota != nil && digest.present && response != nil && response.StatusCode != http.StatusNotModified
	if observe {
		source = quotaSource(quotaInstallation, call.Resource)
		source.App = quotaApp
		if paid {
			span.quota.observeWindow(source, answer, headers, span.quotaAt)
		}
	}
	if paid {
		if CallerOf(ctx) == Other {
			c.reportUntagged(request, call.Installation)
		}
		if record := c.recorder.Load(); record != nil {
			(*record)(call)
		}
	}
	if observe {
		span.quota.observeCounterRefusal(request, response, source, span.quotaAt)
	}
	if accumulator := c.accumulator.Load(); accumulator != nil && !span.free {
		accumulator.Record(call)
	}
}

func (c *Counter) countWindow(installation, resource, kind string, answer Bucket, now time.Time) int {
	w, accepted := c.observe(installation, resource, answer, now)
	if !accepted || w == nil {
		return 0
	}
	w.byKind[kind]++
	if resource != GraphQL || answer.Used <= w.ownUsed {
		return 0
	}
	rise := answer.Used - w.ownUsed
	measured := w.ownUsed > 0
	w.ownUsed = answer.Used
	if !measured {
		if w.bound == nil {
			w.bound = map[string]int{}
		}
		w.bound[kind] += rise
		return 0
	}
	if w.points == nil {
		w.points = map[string]int{}
	}
	w.points[kind] += rise
	return rise
}

func statusClass(status int) string {
	switch {
	case status >= 500:
		return "5xx"
	case status >= 400:
		return "4xx"
	case status >= 300:
		return "3xx"
	}
	return "2xx"
}

func bearer(authorization string) (string, bool) {
	scheme, token, ok := strings.Cut(authorization, " ")
	if !ok || token == "" || (!strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token")) {
		return "", false
	}
	return token, true
}

type bearerDigest struct {
	sum     [sha256.Size]byte
	present bool
}

func digestBearer(header http.Header) bearerDigest {
	if token, ok := bearer(header.Get("Authorization")); ok {
		return bearerDigest{sum: sha256.Sum256([]byte(token)), present: true}
	}
	return bearerDigest{}
}

func epoch(value string) (time.Time, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0).UTC(), true
}

func (c *Counter) AppJWT() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.appJWT)
}

type Bucket struct {
	Used, Limit int
	Reset       time.Time
	Own         map[string]int
}

func CoreBucket(headers http.Header) (Bucket, error) {
	if resource := headers.Get("X-RateLimit-Resource"); resource != Core {
		return Bucket{}, fmt.Errorf("GitHub's answer names the %q counter, not core", resource)
	}
	used, err := strconv.Atoi(headers.Get("X-RateLimit-Used"))
	if err != nil || used < 0 {
		return Bucket{}, fmt.Errorf("GitHub's answer has no non-negative X-RateLimit-Used count: %q", headers.Get("X-RateLimit-Used"))
	}
	limit, err := strconv.Atoi(headers.Get("X-RateLimit-Limit"))
	if err != nil || limit <= 0 {
		return Bucket{}, fmt.Errorf("GitHub's answer has no X-RateLimit-Limit: %q", headers.Get("X-RateLimit-Limit"))
	}
	reset, ok := epoch(headers.Get("X-RateLimit-Reset"))
	if !ok {
		return Bucket{}, fmt.Errorf("GitHub's answer has no X-RateLimit-Reset epoch second: %q", headers.Get("X-RateLimit-Reset"))
	}
	return Bucket{Used: used, Limit: limit, Reset: reset}, nil
}

func GraphQLBucket(body []byte) (Bucket, error) {
	var answer struct {
		Resources struct {
			GraphQL *struct {
				Limit int   `json:"limit"`
				Used  *int  `json:"used"`
				Reset int64 `json:"reset"`
			} `json:"graphql"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Bucket{}, fmt.Errorf("GitHub's rate_limit answer is not JSON: %w", err)
	}
	counter := answer.Resources.GraphQL
	if counter == nil || counter.Limit <= 0 || counter.Used == nil || *counter.Used < 0 || counter.Reset <= 0 {
		return Bucket{}, fmt.Errorf("GitHub's rate_limit answer holds no resources.graphql counter")
	}
	return Bucket{Used: *counter.Used, Limit: counter.Limit, Reset: time.Unix(counter.Reset, 0).UTC()}, nil
}

type Reading struct {
	Program, Process, Project string
	AppID, AppSlug            string
	Owner, InstallationID     string
	Installations             int
	Permissions               map[string]string
	BeforeReset               bool
	Core, GraphQL             Bucket
	CoreWindows               []Window
	GraphQLWindows            []Window
	GraphQLPoints             map[string]int
	GraphQLPointsBound        map[string]int
	AppJWT                    map[string]int
	Error                     string
}

var processStartedAt = time.Now().UTC().Format(time.RFC3339Nano)

func Write(log *slog.Logger, r Reading) {
	attrs := []slog.Attr{
		slog.String("program", r.Program),
		slog.String("process", r.Process),
		slog.String("process_started_at", processStartedAt),
		slog.String("project", r.Project),
		slog.String("app_id", r.AppID),
		slog.String("app_slug", r.AppSlug),
		slog.String("owner", r.Owner),
		slog.String("installation_id", r.InstallationID),
		slog.Int("installations", r.Installations),
	}
	if r.InstallationID != "" {
		permissions := r.Permissions
		if permissions == nil {
			permissions = map[string]string{}
		}
		attrs = append(attrs, slog.Any("permissions", permissions))
	}
	attrs = append(attrs, slog.Bool("before_reset", r.BeforeReset))
	if r.Error != "" {
		attrs = append(attrs, slog.String("error", Clip(r.Error)))
	} else {
		attrs = append(attrs, bucketAttrs(Core, r.Core)...)
		attrs = append(attrs, slog.Any(Core+"_windows", windowsOf(r.CoreWindows)))
		attrs = append(attrs, bucketAttrs(GraphQL, r.GraphQL)...)
		attrs = append(attrs, slog.Any(GraphQL+"_windows", windowsOf(r.GraphQLWindows)))
		if r.GraphQLPoints != nil {
			attrs = append(attrs, slog.Any("graphql_points_own", r.GraphQLPoints))
		}
		if r.GraphQLPointsBound != nil {
			attrs = append(attrs, slog.Any("graphql_points_bound", r.GraphQLPointsBound))
		}
	}
	if r.AppJWT != nil {
		attrs = append(attrs, slog.Any("app_jwt_own", r.AppJWT))
	}
	log.LogAttrs(context.Background(), slog.LevelInfo, Msg, attrs...)
}

const ErrorLimit = 1024

func Clip(value string) string {
	value = strings.ToValidUTF8(value, "\uFFFD")
	if len(value) <= ErrorLimit {
		return value
	}
	marker := " … (cut from " + strconv.Itoa(len(value)) + " bytes)"
	cut := ErrorLimit - len(marker)
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + marker
}

func bucketAttrs(counter string, b Bucket) []slog.Attr {
	own := b.Own
	if own == nil {
		own = map[string]int{}
	}
	return []slog.Attr{
		slog.Int(counter+"_used", b.Used),
		slog.Int(counter+"_limit", b.Limit),
		slog.String(counter+"_reset", b.Reset.UTC().Format(time.RFC3339)),
		slog.Any(counter+"_own", own),
	}
}

type windowLine struct {
	Used  int            `json:"used"`
	Limit int            `json:"limit"`
	Reset string         `json:"reset"`
	Own   map[string]int `json:"own"`
}

func windowsOf(windows []Window) []windowLine {
	lines := make([]windowLine, 0, len(windows))
	for _, w := range windows {
		own := w.Own
		if own == nil {
			own = map[string]int{}
		}
		lines = append(lines, windowLine{Used: w.Used, Limit: w.Limit, Reset: w.Reset.UTC().Format(time.RFC3339), Own: own})
	}
	return lines
}

func Next(now time.Time, resets []time.Time) (at time.Time, beforeReset bool) {
	return NextWithin(now, resets, BeforeReset)
}

func NextWithin(now time.Time, resets []time.Time, lead time.Duration) (at time.Time, beforeReset bool) {
	at = now.Add(Interval)
	for _, reset := range resets {
		until := reset.Sub(now)
		if reset.IsZero() || until <= 0 {
			continue
		}
		if until <= LastMinute {
			return now, true
		}
		if last := reset.Add(-lead); !last.After(at) {
			at, beforeReset = last, true
		}
	}
	return at, beforeReset
}

func InLastMinute(at time.Time, resets ...time.Time) bool {
	for _, reset := range resets {
		if until := reset.Sub(at); until > 0 && until <= LastMinute {
			return true
		}
	}
	return false
}

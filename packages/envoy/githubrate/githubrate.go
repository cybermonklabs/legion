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
	"slices"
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

const resetDrift = 5 * time.Minute

const Msg = "github_rate_reading"

const ConflictMsg = "github_rate_conflict"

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
	counts           map[window]*counted
	resets           map[window][]*resetUsed
	repairCharges    map[window]*repairCharges
	secondary        map[string]time.Time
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

type window struct {
	installation, counter string
}

type counted struct {
	first, reset time.Time
	byKind       map[string]int
	ownUsed      int
	points       map[string]int
	bound        map[string]int
}

type resetUsed struct {
	reset       time.Time
	used, limit int
}

type repairCharges struct {
	inFlight int
	pending  []time.Time
}

type repairTicketKey struct{}

// RepairTicket holds one admission until the transport sees how the request was charged.
type RepairTicket struct {
	counter *Counter
	key     window
	reset   time.Time
	settled bool
}

// RepairBlocked checks the repair ceiling without making a reservation or reading GitHub.
func (c *Counter) RepairBlocked(installation, resource string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, blocked := c.repairWindowLocked(window{installation: installation, counter: resource}, c.now())
	return blocked
}

// AdmitRepair reserves one request against the installation's live observations.
// Where the sampler has no reading for the resource, the request needs no reservation.
// A response without a rise can belong to a reset the sampler has not seen, so the reservation
// counts for at least one hour unless the response proves it was free.
func (c *Counter) AdmitRepair(installation, resource string) (*RepairTicket, bool) {
	if c == nil {
		return nil, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := window{installation: installation, counter: resource}
	now := c.now()
	reset, blocked := c.repairWindowLocked(key, now)
	if blocked || reset.IsZero() {
		return nil, !blocked
	}
	charges := c.repairCharges[key]
	if charges == nil {
		if c.repairCharges == nil {
			c.repairCharges = make(map[window]*repairCharges)
		}
		for other := range c.repairCharges {
			c.repairOutstandingLocked(other, now)
		}
		charges = &repairCharges{}
		c.repairCharges[key] = charges
	}
	charges.inFlight++
	return &RepairTicket{counter: c, key: key, reset: reset}, true
}

// Context attaches an admission to the request that spends it.
func (t *RepairTicket) Context(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, repairTicketKey{}, t)
}

// RepairReserved reports whether the request uses an admission against a rate reading.
func RepairReserved(ctx context.Context) bool {
	ticket, _ := ctx.Value(repairTicketKey{}).(*RepairTicket)
	return ticket != nil
}

// Cancel releases an admission when a later local check refuses to send the request.
func (t *RepairTicket) Cancel() {
	if t == nil {
		return
	}
	t.counter.mu.Lock()
	defer t.counter.mu.Unlock()
	t.finishLocked(true, time.Time{})
}

func (c *Counter) repairOutstandingLocked(key window, now time.Time) int {
	charges := c.repairCharges[key]
	if charges == nil {
		return 0
	}
	charges.pending = slices.DeleteFunc(charges.pending, func(until time.Time) bool {
		return !now.Before(until)
	})
	outstanding := charges.inFlight + len(charges.pending)
	if outstanding == 0 {
		delete(c.repairCharges, key)
	}
	return outstanding
}

func (c *Counter) repairWindowLocked(key window, now time.Time) (time.Time, bool) {
	outstanding := c.repairOutstandingLocked(key, now)
	var latest time.Time
	for _, w := range c.resets[key] {
		if w.limit <= 0 || !now.Before(w.reset) {
			continue
		}
		ceiling := w.limit/5*3 + w.limit%5*3/5
		if w.used >= ceiling-outstanding {
			return time.Time{}, true
		}
		if w.reset.After(latest) {
			latest = w.reset
		}
	}
	return latest, false
}

func (t *RepairTicket) finishLocked(freeOrReflected bool, now time.Time) {
	if t.settled {
		return
	}
	t.settled = true
	charges := t.counter.repairCharges[t.key]
	charges.inFlight--
	if !freeOrReflected {
		until := now.Add(time.Hour)
		if t.reset.After(until) {
			until = t.reset
		}
		charges.pending = append(charges.pending, until)
	}
	if charges.inFlight == 0 && len(charges.pending) == 0 {
		delete(t.counter.repairCharges, t.key)
	}
}

func NewCounter() *Counter {
	return NewCounterWithClock(time.Now)
}

func NewCounterWithClock(now func() time.Time) *Counter {
	return &Counter{
		now: now, tokens: map[[sha256.Size]byte]registration{}, counts: map[window]*counted{}, resets: map[window][]*resetUsed{},
		secondary: map[string]time.Time{}, appJWT: map[string]int{},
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
	if ticket, _ := request.Context().Value(repairTicketKey{}).(*RepairTicket); ticket != nil && ticket.counter == t.counter {
		defer func() {
			t.counter.mu.Lock()
			defer t.counter.mu.Unlock()
			ticket.finishLocked(span.free || errors.Is(err, errReceiptStreamClosed) ||
				response != nil && response.StatusCode == http.StatusNotModified, t.counter.now())
		}()
	}
	took := time.Since(sent)
	if !span.answered.IsZero() {
		took = span.answered.Sub(span.sent)
	}
	if err != nil {
		if counted && !span.free && !errors.Is(err, errReceiptStreamClosed) {
			t.counter.count(request, nil, took, span, true, digestBearer(request.Header))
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
	if refusal && digest.present {
		t.counter.noteSecondary(digest.sum, response)
	}
	if counted && (!span.free || span.quota != nil && refusal) {
		t.counter.count(request, response, took, span, paid, digest)
	}
	return response, nil
}

type callSpan struct {
	caller         string
	sent, answered time.Time
	free           bool
	quota          *QuotaObserver
	quotaAt        time.Time
	quotaDigest    bearerDigest
	installation   string
	app            string
}

type callSpanKey struct{}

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

func (c *Counter) noteSecondary(hash [sha256.Size]byte, response *http.Response) {
	c.mu.Lock()
	held, registered := c.tokens[hash]
	at := c.now()
	c.mu.Unlock()
	if !registered || !held.installationAt(at) {
		return
	}
	if classifyRefusal(response) == SecondaryLimit {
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
}

func peekBody(response *http.Response) []byte {
	if body, ok := response.Body.(quotaBodySnapshotter); ok {
		head, _ := body.QuotaBodySnapshot()
		return head
	}
	if response.Body == nil {
		return nil
	}
	head, err := io.ReadAll(io.LimitReader(response.Body, limitPeek))
	var rest io.Reader = response.Body
	if err != nil {
		rest = peekReadError{err}
	}
	response.Body = &peekedRefusalBody{
		Reader: io.MultiReader(bytes.NewReader(head), rest), Closer: response.Body,
		head: head, complete: err == nil && len(head) < limitPeek,
	}
	if err != nil {
		return nil
	}
	return head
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

func (c *Counter) count(request *http.Request, response *http.Response, took time.Duration, span *callSpan, paid bool, digest bearerDigest) {
	ctx := request.Context()
	call := Call{Installation: None, Resource: None, Caller: span.caller, Method: requestMethod(request), StatusClass: StatusError, Duration: took}
	var headers http.Header
	if response != nil {
		headers = response.Header
		call.Status = response.StatusCode
	}
	var answer Bucket
	if headers != nil {
		call.StatusClass = statusClass(response.StatusCode)
		if resource := headers.Get("X-RateLimit-Resource"); resource != "" {
			call.Resource = resource
		}
		answer = answerBucket(headers)
	}
	app, _ := ctx.Value(appKey{}).(string)
	quotaInstallation, quotaApp := span.installation, span.app
	c.mu.Lock()
	now := c.now()
	held, registered := c.tokens[digest.sum]
	switch {
	case digest.present && registered && held.installationAt(now):
		call.Installation = held.installation
		if paid && headers != nil && (call.Resource == Core || call.Resource == GraphQL) {
			ticket, _ := ctx.Value(repairTicketKey{}).(*RepairTicket)
			if ticket != nil && ticket.counter == c && ticket.key == (window{installation: held.installation, counter: call.Resource}) &&
				answer.Limit > 0 && now.Before(answer.Reset) {
				if previous := ownReset(c.resets[ticket.key], answer.Reset); previous != nil && answer.Used > previous.used {
					ticket.finishLocked(true, now)
				}
			}
			call.Points = c.countWindow(held.installation, call.Resource, call.Caller, answer, now)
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
	counts, accepted := c.observe(installation, resource, answer, now, false)
	if !accepted || counts == nil {
		return 0
	}
	counts.byKind[kind]++
	if resource != GraphQL || answer.Used <= counts.ownUsed {
		return 0
	}
	rise := answer.Used - counts.ownUsed
	measured := counts.ownUsed > 0
	counts.ownUsed = answer.Used
	if !measured {
		if counts.bound == nil {
			counts.bound = map[string]int{}
		}
		counts.bound[kind] += rise
		return 0
	}
	if counts.points == nil {
		counts.points = map[string]int{}
	}
	counts.points[kind] += rise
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

func (c *Counter) observe(installation, resource string, bucket Bucket, now time.Time, sampled bool) (*counted, bool) {
	key := window{installation: installation, counter: resource}
	c.record(key, bucket, now, sampled)
	counts := c.counts[key]
	if bucket.Used == 0 {
		if counts != nil && now.Before(counts.reset) {
			return counts, true
		}
		return nil, true
	}
	if counts != nil && !counts.reset.IsZero() {
		if now.Before(counts.reset) {
			if !bucket.Reset.IsZero() && (bucket.Reset.Sub(counts.first) > resetDrift || counts.first.Sub(bucket.Reset) > resetDrift) {
				return counts, false
			}
		} else {
			if !bucket.Reset.After(now) {
				return counts, false
			}
			counts = nil
		}
	}
	if counts == nil {
		counts = &counted{byKind: map[string]int{}}
		c.counts[key] = counts
	}
	if counts.first.IsZero() {
		counts.first = bucket.Reset
	}
	if bucket.Reset.After(counts.reset) {
		counts.reset = bucket.Reset
	}
	return counts, true
}

// record keeps the largest used count for each reset and drops resets that have passed. GitHub
// can name one counter's reset a second apart across answers, so these counts keep each reset.
// A sampler can report an idle reset. An idle response to a call does not establish a reading.
func (c *Counter) record(key window, answer Bucket, now time.Time, sampled bool) {
	for k, held := range c.resets {
		if held = slices.DeleteFunc(held, func(r *resetUsed) bool { return !now.Before(r.reset) }); len(held) == 0 {
			delete(c.resets, k)
		} else {
			c.resets[k] = held
		}
	}
	if answer.Used < 0 || (answer.Used == 0 && (!sampled || answer.Limit <= 0)) || !now.Before(answer.Reset) {
		return
	}
	r := ownReset(c.resets[key], answer.Reset)
	if r == nil {
		r = &resetUsed{reset: answer.Reset}
		c.resets[key] = append(c.resets[key], r)
	}
	r.used = max(r.used, answer.Used)
	if answer.Limit > 0 {
		r.limit = answer.Limit
	}
}

func ownReset(held []*resetUsed, reset time.Time) *resetUsed {
	if i := slices.IndexFunc(held, func(r *resetUsed) bool { return r.reset.Equal(reset) }); i >= 0 {
		return held[i]
	}
	return nil
}

// Observe records GitHub's answer on resource and returns the reading to publish for it: the
// answer's reset, or the established window's when the answer is idle or conflicts with it, with
// the largest used count and the limit GitHub named for that exact reset alone. The counter drops
// passed resets. If the reading returns GitHub's own reset without a retained count, it carries
// that answer's used count and limit, including zero usage. A bucket with a limit of 0 or
// a used count below 0 (answerBucket's mark of a missing header) is no answer and carries nothing.
// When no answer GitHub gave names a count for the reading's reset, Used and Limit are 0: GitHub
// never names a limit of 0 (CoreBucket, GraphQLBucket), so a limit of 0 says the reading has no
// count. The error says the answer's reset conflicts with the established window.
func (c *Counter) Observe(installation, resource string, bucket Bucket) (Bucket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts, accepted := c.observe(installation, resource, bucket, c.now(), true)
	if counts == nil {
		return bucket, nil
	}
	reset := counts.reset
	if accepted && bucket.Used > 0 && !bucket.Reset.IsZero() {
		reset = bucket.Reset
	}
	held := Bucket{Reset: reset}
	if r := ownReset(c.resets[window{installation: installation, counter: resource}], reset); r != nil {
		held.Used, held.Limit = r.used, r.limit
	} else if bucket.Limit > 0 && bucket.Used >= 0 && bucket.Reset.Equal(reset) {
		held.Used, held.Limit = bucket.Used, bucket.Limit
	}
	if !accepted {
		return held, fmt.Errorf("conflicting %s rate reading: reset %s does not match established reset %s",
			resource, bucket.Reset.UTC().Format(time.RFC3339), counts.reset.UTC().Format(time.RFC3339))
	}
	return held, nil
}

func WriteConflict(log *slog.Logger, reading *Reading, resource string, answer *Bucket, conflict error) {
	if conflict == nil {
		return
	}
	log.LogAttrs(context.Background(), slog.LevelWarn, ConflictMsg,
		slog.String("program", reading.Program),
		slog.String("process", reading.Process),
		slog.String("process_started_at", processStartedAt),
		slog.String("app_id", reading.AppID),
		slog.String("owner", reading.Owner),
		slog.String("installation_id", reading.InstallationID),
		slog.String("counter", resource),
		slog.Int(resource+"_used", answer.Used),
		slog.Int(resource+"_limit", answer.Limit),
		slog.String(resource+"_reset", answer.Reset.UTC().Format(time.RFC3339)),
		slog.String("conflict", conflict.Error()))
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

func (c *Counter) Own(installation string) (core, graphql map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.own(installation, Core), c.own(installation, GraphQL)
}

func (c *Counter) own(installation, counter string) map[string]int {
	counts := c.established(installation, counter)
	if counts == nil {
		return map[string]int{}
	}
	return maps.Clone(counts.byKind)
}

func (c *Counter) established(installation, counter string) *counted {
	counts := c.counts[window{installation: installation, counter: counter}]
	if counts == nil || (!counts.reset.IsZero() && !c.now().Before(counts.reset)) {
		return nil
	}
	return counts
}

func (c *Counter) OwnWithPoints(installation string, includeCore bool) (core, graphql, points, bound map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	points, bound = map[string]int{}, map[string]int{}
	if counts := c.established(installation, GraphQL); counts != nil {
		maps.Copy(points, counts.points)
		maps.Copy(bound, counts.bound)
	}
	if includeCore {
		core = c.own(installation, Core)
	}
	return core, c.own(installation, GraphQL), points, bound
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
		attrs = append(attrs, bucketAttrs(GraphQL, r.GraphQL)...)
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
	attrs := []slog.Attr{
		slog.Int(counter+"_used", b.Used),
		slog.Int(counter+"_limit", b.Limit),
		slog.String(counter+"_reset", b.Reset.UTC().Format(time.RFC3339)),
	}
	if b.Own != nil {
		attrs = append(attrs, slog.Any(counter+"_own", b.Own))
	}
	return attrs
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

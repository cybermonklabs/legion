// Package githubrate is the GitHub rate reading the Legion daemon and Dispatch both log: one JSON
// line, github_rate_reading, for each installation of a GitHub App, with the used count, the limit
// and the reset of the installation's REST core counter and its GraphQL counter as the reading's
// own answer named them, the program's own calls on each counter by caller kind, summed over every
// live window of that counter, and each live window apart (core_windows, graphql_windows). A
// program may add to the line the GraphQL points its own calls spent on the installation in those
// windows, as measured points and a point bound, and its calls under the App's JWT since it
// started, each by caller kind (Reading.GraphQLPoints, Reading.GraphQLPointsBound, Reading.AppJWT).
//
// GitHub keeps several windows of one installation's counter at once, the endpoint choosing which
// one charges a call, each with its own used count, limit and reset. A Counter keeps every live
// window, each answer counted in the window whose first reset lies within ResetDrift of the
// answer's reset, and each window until its own reset; an answer that names no window (an idle
// one, one with no reset) opens none. It also remembers the window the last answer of each route
// named (Route, Counter.LastWindow), the one thing a caller can know before a call of which window
// that call lands on.
//
// GitHub budgets each installation, not each program, and gives no breakdown by caller. Its used
// counts are REST requests or GraphQL points; the own counts are answered calls (Counter), a 304
// Not Modified, which GitHub does not charge, aside. A GraphQL call can cost several points, and a
// refused REST call can cost nothing, so subtracting the own counts does not measure the use of
// every other holder. The measured GraphQL points are the rises of GitHub's used count that the
// program's own answers named, so a rise can hold points another holder spent between two of them.
// An answer with no earlier used count of the program's own in its window to rise from, such as
// the first of a window, adds its whole used count to the point bound instead: GitHub's count
// since the reset includes that answer's own cost and every other holder's points. Each rise and
// each bound goes to the caller kind of the answer that made it, so a kind's figures are the rises
// and bounds its answers made, not its own cost: a costly answer that arrives after another kind's
// higher count adds nothing. Their sum over every kind, in each window, is the largest used count
// the program's own answers named in it, so it bounds the points of every own call GitHub charged
// up to that answer; a call charged after it, one whose answer named no used count or never came,
// is in neither.
//
// Beside the reading, a Counter tells a recorder of every call it sees (Counter.SetRecorder),
// whatever signs it and whatever budget GitHub names, for a program's metrics. A call whose
// context carries no caller kind counts under Other, and the first call of each code path that
// makes one logs a line naming that path (UntaggedMsg, Counter.SetUntaggedLog).
//
// Native cost receipts retain sent attempts, answered REST request units and received GraphQL
// primary points independently of those legacy counts. ReadNativeCost checks their stream and
// independent process membership against a prospectively registered interval and native budgets.
//
// It is a package of its own, outside internal/, because the daemon (packages/daemon, module
// github.com/sjawhar/legion/daemon) is a Go module of its own, and Go's internal rule bars it from
// this module's internal packages. It holds standard library code only.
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

// Interval is how often a program reads each installation. LastMinute is the window in which a
// reading is the counter's last reading before its reset, and BeforeReset is the aim within that
// window (Next), leaving room for the pass and for drift in GitHub's reset headers.
const (
	Interval    = 10 * time.Minute
	LastMinute  = time.Minute
	BeforeReset = 45 * time.Second
)

const ResetDrift = 5 * time.Minute

// Msg is the message of the reading line, the name a log query filters on.
const Msg = "github_rate_reading"

// Other is the caller kind of a call whose context no caller tagged (CallerOf).
const Other = "other"

// The two counters a reading reads, by the name GitHub's X-RateLimit-Resource header gives each.
const (
	Core    = "core"
	GraphQL = "graphql"
)

// None is the installation of a call that carries no registered installation token and that the
// App's JWT did not sign (WithApp), and the resource of an answer that names none or of a call that
// got none.
const None = "none"

// StatusError is the status class of a call that got no answer: its transport's error, such as a
// refused connection, a timeout or the end of its context.
const StatusError = "error"

type callerKey struct{}

// WithCaller tags ctx's calls to GitHub as the caller kind kind: one code path that calls GitHub,
// such as a sweep, a reconcile pass or the reading itself. A Counter's Transport counts each call
// under the kind its request's context carries.
func WithCaller(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, callerKey{}, kind)
}

// CallerOf is the caller kind ctx carries (WithCaller), Other when no caller tagged it.
func CallerOf(ctx context.Context) string {
	if kind, _ := ctx.Value(callerKey{}).(string); kind != "" {
		return kind
	}
	return Other
}

type withoutCountKey struct{}

// WithoutCounting marks a non-GitHub request sent through the GitHub transport. It leaves native
// receipts unchanged but excludes the request from the GitHub counts.
func WithoutCounting(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutCountKey{}, true)
}

// Counted reports whether a request sent on ctx counts as a call to GitHub: false where
// WithoutCounting marked ctx. Dispatch's access line reads it too (accesslog.GitHubTransport), so
// neither counts a request WithoutCounting marks. The two differ on the rest: a Counter counts no
// 304 answer and no GET /rate_limit (Transport), which GitHub does not charge, and the access line
// counts both.
func Counted(ctx context.Context) bool {
	skip, _ := ctx.Value(withoutCountKey{}).(bool)
	return !skip
}

type appKey struct{}

// WithApp marks ctx's calls to GitHub as calls the App's JWT signs, app being the App's id: a
// Counter's Transport counts each answer to one under the installation AppKey(app), app-<app>,
// whether or not RegisterApp registered the JWT, and among the App's calls (AppJWT). GitHub
// charges those calls to no installation, so no installation's window takes them.
func WithApp(ctx context.Context, app string) context.Context {
	return context.WithValue(ctx, appKey{}, AppKey(app))
}

// Call is one call to GitHub as a Counter tells its recorder of it (SetRecorder): Installation is
// the installation of the registered installation token it carried, app-<id> for a call the App's
// JWT signed (WithApp), and None for any other; Resource is the budget the answer's
// X-RateLimit-Resource names, None where it names none or there was no answer; Caller is the
// caller kind (CallerOf);
// StatusClass is the answer's 2xx, 3xx, 4xx or 5xx, or StatusError; Status is the answer's HTTP
// status, 0 where there was no answer; Duration is the time from the request to the answer's
// headers, or to the transport's error; and Points is the GraphQL points the answer's rise
// measured (Transport), zero for any other, an answer the point bound takes among them.
type Call struct {
	Installation, Resource, Caller, StatusClass string
	Status                                      int
	Duration                                    time.Duration
	Points                                      int
}

const tokenLife = 2 * time.Hour

var rateLimitPaths = map[string]bool{"/rate_limit": true, "/api/v3/rate_limit": true}

// Counter counts the calls a program makes to GitHub. For the installation tokens it registered,
// it counts the calls on each installation's core and GraphQL counters by caller kind, and the
// GraphQL points they cost, measured or bounded, in each live window of each counter as GitHub's
// answers name it (Own, Snapshot), and notes the secondary limits GitHub answers those tokens with
// (SecondaryUntil). It keeps every live window of each counter, those of search and GitHub's other
// resources among them, each until its own reset, remembers which window the last answer of each
// route of each installation named (LastWindow), and matches a hold's window to it (MatchesWindow).
// It counts the calls the App's JWT signs by caller kind since it was made (AppJWT), and tells its
// recorder of every call (SetRecorder). It keeps the SHA-256 of each token it is given, never the
// token. It is the program's own: a secondary limit another program, or another process of the
// same program, met is not in it.
type Counter struct {
	mu               sync.Mutex
	now              func() time.Time
	tokens           map[[sha256.Size]byte]registration
	counts           map[counterKey][]*counted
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
	at           time.Time

	credential string
}

func (r registration) installationAt(now time.Time) bool {
	return r.credential == "" && now.Sub(r.at) <= tokenLife
}

// NewCounter makes an empty Counter.
func NewCounter() *Counter {
	return NewCounterWithClock(time.Now)
}

// NewCounterWithClock makes an empty Counter whose windows and token lifetimes use now.
// A reader using a different clock must give the Counter that same clock.
func NewCounterWithClock(now func() time.Time) *Counter {
	return &Counter{
		now: now, tokens: map[[sha256.Size]byte]registration{}, counts: map[counterKey][]*counted{},
		secondary: map[string]time.Time{}, routes: map[routeKey]routeWindow{}, appJWT: map[string]int{},
	}
}

// Register says token is an installation token of installation, so the calls made with it are
// counted under that installation. Each registration lasts past the life GitHub gives the token,
// and a registration past it is dropped here.
func (c *Counter) Register(token, installation string) {
	if token == "" || installation == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.register(hash, registration{installation: installation, at: now})
}

func (c *Counter) register(hash [sha256.Size]byte, fresh registration) {
	for held, registered := range c.tokens {
		if fresh.at.Sub(registered.at) > tokenLife {
			delete(c.tokens, held)
		}
	}
	c.tokens[hash] = fresh
}

// SetRecorder makes record be told of each call the Counter's Transport counts, once the Counter
// has counted it and outside its lock: every answer, whatever signs the call and whatever budget
// GitHub names, and every call that got no answer, but neither GET /rate_limit nor a 304, which
// cost nothing (Transport). It may be set while calls are in flight, each of which tells the
// recorder set when it ends. A nil record records nothing.
func (c *Counter) SetRecorder(record func(Call)) {
	if record == nil {
		c.recorder.Store(nil)
		return
	}
	c.recorder.Store(&record)
}

// SetAccumulator makes a take each call the Counter's Transport counts, as the recorder is told of
// it, and each answer of 304 Not Modified, which the Counter's own counts and its recorder leave
// out (GitHub charges it nothing) and a github_rate message counts under status class 304: the
// calls a program's github_rate messages carry (Accumulator). GET /rate_limit is taken no more
// than it is counted. With holds, each secondary limit the Counter notes (SecondaryUntil) is also
// a hold a takes, under the installation it holds, cause secondary_limit: for a program that keeps
// no ledger of its holds besides its Counter (the Legion daemon). Dispatch's ledger
// (githubapp's ratelimit.Store) reports its own holds, so Dispatch passes false. A nil a takes
// nothing.
func (c *Counter) SetAccumulator(a *Accumulator, holds bool) {
	c.secondaryHolds.Store(holds)
	c.accumulator.Store(a)
}

// OnInstallation names see, which SeeInstallation tells of each installation a client of the
// process registers a token of, with the App it is of and the account it is on: the installations
// a process meets beside those a list names (Dispatch's github_rate set takes them). nil names none.
func (c *Counter) OnInstallation(see func(app, installation, account string)) {
	if see == nil {
		c.installationSeen.Store(nil)
		return
	}
	c.installationSeen.Store(&see)
}

// SeeInstallation tells the function OnInstallation named of app's installation on account, whose
// token a client registered (Register) or is about to. A nil Counter, or one that names none, is
// told nothing.
func (c *Counter) SeeInstallation(app, installation, account string) {
	if c == nil {
		return
	}
	if see := c.installationSeen.Load(); see != nil {
		(*see)(app, installation, account)
	}
}

// Accumulator is the Accumulator SetAccumulator gave the Counter, nil where none: a program's
// ledger of holds hands it the holds it sets (Accumulator.AddHold).
func (c *Counter) Accumulator() *Accumulator {
	return c.accumulator.Load()
}

// Transport is base, or http.DefaultTransport when base is nil, counting each call to GitHub
// (count): under the installation of the registered installation token its Authorization header
// carries, else app-<id> where the App's JWT signs it (WithApp), else None; under the budget the
// answer's X-RateLimit-Resource names, None where it names none; and under the caller kind of the
// request's context (CallerOf). A call that gets no answer is counted with status class
// StatusError and resource None. An answer to a registered installation token moves one of that
// installation's windows of the counter its X-RateLimit-Resource names, and, on core or graphql,
// its own counts and its GraphQL points (observe): an answer goes to the live window whose first
// reset lies within ResetDrift of its reset, and opens a window of its own where none does and its
// reset is still ahead; each window leaves at its own reset. An answer that names no window opens
// none: an idle answer (X-RateLimit-Used 0) counts in the window its reset matches, else in the
// only live window, and moves none; an answer with no reset counts in the only live window; and a
// non-idle one whose reset has passed counts in none. A GraphQL answer costs the rise of its
// X-RateLimit-Used over the largest used count its window's earlier counted answers named
// (countWindow), none for an equal or a lower count; an answer with no such count before it, the
// first of a window among them, costs none and adds its whole used count to the window's point
// bound (Snapshot). The final answer of a call to a registered installation token that names a
// window (NamedWindow) and either a used count above 0, and is no secondary limit, or is GitHub's
// primary refusal (ClassifyLimit), is also the window its route last answered on (LastWindow),
// credited to the route of the call's first request (WithRoute); a redirect's own answer, and an
// answer whose body was not read whole (Incomplete), names none. Neither GET /rate_limit under
// the client's API base URL nor a 304 Not Modified is counted: GitHub charges neither for an
// authenticated request. A repository named rate_limit is still counted. The transport
// also notes each secondary limit GitHub answers a registered installation token with
// (SecondaryUntil). An App JWT registered with RegisterApp is no installation token: its calls are
// counted under the App only where WithApp marks them, and under None otherwise. Nor is a user
// token RegisterUser registered: its calls are counted under None. When a receipt stream is
// installed, every attempt is also recorded on it, apart from these counts (SetReceiptStream):
// Transport is CountingTransport over ReceiptTransport.
func (c *Counter) Transport(api string, base http.RoundTripper) http.RoundTripper {
	return c.CountingTransport(api, c.ReceiptTransport(base))
}

// CountingTransport is Transport without the receipt stream: it counts each call and notes each
// secondary limit as Transport does, and records no attempt. A client that reads or replaces an
// answer's body under the counter puts ReceiptTransport under that reading and CountingTransport
// outside it, so each answer receipt keeps the time its headers arrived. The duration it counts
// runs to the answer's headers where a ReceiptTransport under it marks them (callSpan), and else
// to the answer of the transport it wraps. api is the client's API base URL, as Transport takes
// it.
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

// ReceiptTransport is base, or http.DefaultTransport when base is nil, recording each attempt and
// its answer on the receipt stream (SetReceiptStream) and counting nothing. It sends nothing once
// the stream is closed. Under a CountingTransport it also marks when it sent each call and when
// the answer's headers arrived, and that counter counts the time between as the call's duration,
// so where it sits decides what the duration covers.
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
	span := &callSpan{free: request.URL.Path == t.rateLimit}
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
	sent, answered time.Time
	free           bool
	incomplete     bool
	quota          *QuotaObserver
	quotaAt        time.Time
	quotaDigest    bearerDigest
	installation   string
}

type callSpanKey struct{}

// Incomplete marks the call ctx carries, under a CountingTransport, as answered with a body that
// was not read whole: a transport below the counter that read the body and met a read error, or
// its own bound, calls it. The call still counts, by the answer's headers, but its answer teaches
// its route no window (count): what the cut body would have said, a secondary limit's wording
// among it, is lost, and the caller gets the read error, not the answer. A ctx no CountingTransport
// marked is left as it is.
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
		span.installation = held.installation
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

// SecondaryUntil is the end of the latest secondary limit GitHub answered one of installation's
// registered tokens with, and the zero time when none was. A time already past is a limit that
// ended; the caller compares it with its own clock. It is this Counter's alone, so it holds the
// limits the calls counted through it met: every client of a process that counts through the one
// Counter, and no other process.
func (c *Counter) SecondaryUntil(installation string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.secondary[installation]
}

func (c *Counter) count(request *http.Request, response *http.Response, took time.Duration, span *callSpan, paid bool, kind LimitKind, digest bearerDigest) {
	ctx := request.Context()
	call := Call{Installation: None, Resource: None, Caller: CallerOf(ctx), StatusClass: StatusError, Duration: took}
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
		if paid && headers != nil {
			c.appJWT[call.Caller]++
		}
	}
	c.mu.Unlock()
	var source QuotaSource
	observe := span.quota != nil && digest.present && response != nil && response.StatusCode != http.StatusNotModified
	if observe {
		source = quotaSource(span.installation, call.Resource)
		if paid {
			span.quota.observeWindow(source, answer, headers, span.quotaAt)
		}
	}
	if paid {
		if call.Caller == Other {
			if caller, _ := ctx.Value(callerKey{}).(string); caller == "" {
				c.reportUntagged(request, call.Installation)
			}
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

// AppJWT is the answered calls the App's JWT signed (WithApp) since the Counter was made, by
// caller kind: empty, never nil, where there was none. It is never reset: GitHub charges those
// calls to no installation, so there is no installation's counter whose reset would end them.
func (c *Counter) AppJWT() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.appJWT)
}

// Bucket is one counter of one installation as a reading reads it: GitHub's used count, limit and
// reset, and the program's own calls by caller kind summed across its live windows.
type Bucket struct {
	Used, Limit int
	Reset       time.Time
	Own         map[string]int
}

// CoreBucket is the REST core counter as the headers of a REST answer name it, the answer a
// reading takes it from: GET /repos/OWNER/REPO/actions/workflows?per_page=1. An answer whose
// X-RateLimit-Resource is not core, or that lacks the used count, the limit or the reset, is
// refused, so no reading carries a counter GitHub did not answer.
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

// GraphQLBucket is the GraphQL counter GET /rate_limit's answer, body, names as resources.graphql.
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

// Reading is one installation's reading, the line Write logs.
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

// Write logs one rate reading at info (Msg), with its process and start time, project, App,
// installation, permissions and whether a reset is in its last minute. For each counter it logs
// the probe's used count, limit and reset, own calls summed by caller kind, and each live window
// separately. GraphQL points and their bound are optional. A failed reading carries the error
// instead of the counters, windows and points. A line with an installation includes permissions
// even on failure. AppJWT, if set, counts the App's calls on both successful and failed readings.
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
		attrs = append(attrs, slog.String("error", errorText(r.Error)))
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

// ErrorLimit is the most bytes a line's error holds, as a recorded GitHub read's cause does
// (Dispatch's github_read_attempts). A refusal's error carries GitHub's whole body, up to a
// megabyte, and a log store cuts a line that long short or drops it (Cloud Logging at 256 KiB).
const ErrorLimit = 1024

func errorText(value string) string {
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

// Next is NextWithin with the default BeforeReset lead.
func Next(now time.Time, resets []time.Time) (at time.Time, beforeReset bool) {
	return NextWithin(now, resets, BeforeReset)
}

// NextWithin is when the next reading is due after one at now, leading each reset by lead, which is
// positive and at most LastMinute. resets are the resets its caller has read
// and not yet read in their last minute (InLastMinute at the read that named each); the caller
// passes no other. A reset in the future and within LastMinute of now is due at once: at is now and
// beforeReset true, so a pass that ended inside a counter's last minute it began outside of still
// reads that counter there. Otherwise the earliest reset less lead, when that comes before
// now+Interval, is due with beforeReset true, and otherwise the next reading is now+Interval. A
// caller that passed a reset it had already read in its last minute would be told to read it again
// at once, so it passes only those it has not; that also keeps a reset whose header drifts a second
// later from asking for a second reading. A zero reset, a failed reading's, is none, and so is one
// that is not in the future.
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

// InLastMinute says whether a reading at at is in the last minute before one of its counters
// resets. It uses that reading's own resets, since another installation in the same pass can
// have its reset much later, and a regular pass can already land in a counter's last minute.
func InLastMinute(at time.Time, resets ...time.Time) bool {
	for _, reset := range resets {
		if until := reset.Sub(at); until > 0 && until <= LastMinute {
			return true
		}
	}
	return false
}

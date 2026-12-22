// Package githubrate is the GitHub rate reading the Legion daemon and Dispatch both log: one JSON
// line, github_rate_reading, for each installation of a GitHub App, with the used count, the limit
// and the reset of the installation's REST core counter and its GraphQL counter, and the count of
// the program's own calls on each counter since that counter's last reset, by caller kind. A
// program may add to the line the GraphQL points its own calls spent on the installation since
// that counter's last reset, as measured points and a point bound, and its calls under the App's
// JWT since it started, each by caller kind (Reading.GraphQLPoints, Reading.GraphQLPointsBound,
// Reading.AppJWT).
//
// GitHub budgets each installation, not each program, and gives no breakdown by caller. Its used
// counts are REST requests or GraphQL points; the own counts are answered calls (Counter), a 304
// Not Modified, which GitHub does not charge, aside. A GraphQL call can cost several points, and a
// refused REST call can cost nothing, so subtracting the own counts does not measure the use of
// every other holder. The measured GraphQL points are the rises of GitHub's used count that the
// program's own answers named, so a rise can hold points another holder spent between two of them.
// An answer with no earlier used count of the program's own in its window to rise from, such as
// the first of a window, adds its whole used count to the point bound instead: GitHub's count
// since the reset includes that answer's own cost and every other holder's points. So each is an
// upper bound of the points of the answers it counts, not their exact cost. Their sum is the
// largest used count the program's own answers named in the window, so it bounds the points of
// every own call GitHub charged up to that answer; a call charged after it, one whose answer named
// no used count or never came, is in neither.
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

// resetDrift bounds every accepted reset against the first reset of its still-live window.
// A different window can begin only after the established window expires.
const resetDrift = 5 * time.Minute

// Msg is the message of the reading line, the name a log query filters on.
const Msg = "github_rate_reading"

// ConflictMsg is a diagnostic line, separate from a successful rate reading.
const ConflictMsg = "github_rate_conflict"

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

// tokenLife is how long a registration names its token's installation: past the hour GitHub gives
// an installation token, so a token is counted for the whole of its life, and no registration of
// a token that can no longer call GitHub is kept beyond it.
const tokenLife = 2 * time.Hour

// rateLimitPaths are GitHub's GET /rate_limit at its API root and at a GitHub Enterprise Server's,
// whose REST root is /api/v3. The endpoint costs nothing (GitHub's rate-limit page: "Calling this
// endpoint does not count against your REST API rate limit"). QuotaObserver.ObserveResponse, which
// sees an upstream path and no client, opens no quota window for them; a counting transport
// instead knows its own client's root (rateLimitPath).
var rateLimitPaths = map[string]bool{"/rate_limit": true, "/api/v3/rate_limit": true}

// Counter counts the calls a program makes to GitHub. For the installation tokens it registered,
// it counts the calls on each installation's core and GraphQL counters by caller kind, and the
// GraphQL points they cost, measured or bounded, since each counter's last reset as GitHub's
// answers name it (Own, OwnWithPoints), and notes the secondary limits GitHub answers those
// tokens with (SecondaryUntil). It counts the calls the App's JWT signs by caller kind since it
// was made (AppJWT), and tells its recorder of every call (SetRecorder). It keeps the SHA-256 of
// each token it is given, never the token. It is the program's own: a secondary limit another
// program, or another process of the same program, met is not in it.
type Counter struct {
	mu        sync.Mutex
	now       func() time.Time
	tokens    map[[sha256.Size]byte]registration
	counts    map[window]*counted
	secondary map[string]time.Time
	// appJWT is the answered calls the App's JWT signed (WithApp) by caller kind, never reset.
	appJWT map[string]int
	// recorder is told of each call (SetRecorder); nil records nothing.
	recorder atomic.Pointer[func(Call)]
	// accumulator takes each call and each 304 (SetAccumulator); nil takes nothing.
	accumulator atomic.Pointer[Accumulator]
	// installationSeen is told of each installation a client of the process registers a token of,
	// with its App and account (OnInstallation, SeeInstallation); nil is told nothing.
	installationSeen atomic.Pointer[func(app, installation, account string)]
	// secondaryHolds is whether each secondary limit noted is a hold the accumulator takes.
	secondaryHolds atomic.Bool
	quota          atomic.Pointer[QuotaObserver]
	receipts       *ReceiptStream
	// untagged is the code paths of the calls that carried no caller kind, each logged once.
	untagged untaggedPaths
}

// registration names a token's installation or the credential of a token that is no
// installation's, and records when it was registered.
type registration struct {
	installation string
	at           time.Time

	// credential marks a token that spends no installation's budget: "app" for an App JWT
	// (RegisterApp), "user" for a person's user access token (RegisterUser). It names no
	// installation, so neither count nor noteSecondary takes it for an installation token, and
	// native receipts name it.
	credential string
}

// installationAt is whether r names an installation token, registered within tokenLife of now: the
// test every call counted under its installation passes (count, noteSecondary, Refused).
func (r registration) installationAt(now time.Time) bool {
	return r.credential == "" && now.Sub(r.at) <= tokenLife
}

// window is one counter of one installation.
type window struct {
	installation, counter string
}

// counted is one window's first reset, bounded expiry, calls and largest observed used count, and
// for a GraphQL window the largest used count its counted answers named (ownUsed), and by caller
// kind the points their rises measured and the point bound of those that had none to rise from,
// each map nil until it holds a kind.
type counted struct {
	first, reset time.Time
	used, limit  int
	byKind       map[string]int
	ownUsed      int
	points       map[string]int
	bound        map[string]int
}

// NewCounter makes an empty Counter.
func NewCounter() *Counter {
	return NewCounterWithClock(time.Now)
}

// NewCounterWithClock makes an empty Counter whose windows and token lifetimes use now.
// A reader using a different clock must give the Counter that same clock.
func NewCounterWithClock(now func() time.Time) *Counter {
	return &Counter{
		now: now, tokens: map[[sha256.Size]byte]registration{}, counts: map[window]*counted{},
		secondary: map[string]time.Time{}, appJWT: map[string]int{},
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

// register prunes both installation tokens and short-lived App JWT registrations.
// The caller holds c.mu.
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
// StatusError and resource None. Only an answer to a registered installation token on core or
// graphql moves that installation's window, its own counts and its GraphQL points: a different
// reset starts a new window only after the held window expires; conflicting non-idle answers are
// ignored; idle answers count in a live window but move none. A GraphQL answer there costs the
// rise of its X-RateLimit-Used over the largest used count the window's earlier counted answers
// named (countWindow), none for an equal or a lower count; an answer with no such count before
// it, the first of a window among them, costs none and adds its whole used count to the window's
// point bound (OwnWithPoints). Neither GitHub's GET /rate_limit endpoint under the client's API
// base URL api ("https://api.github.com" puts it at /rate_limit, a GitHub Enterprise Server's
// "https://host/api/v3" at /api/v3/rate_limit), which costs nothing (GitHub's rate-limit page:
// "Calling this endpoint does not count against your REST API rate limit"), nor an answer of 304
// Not Modified, which GitHub charges an authenticated request nothing for, is ever counted; a
// repository named rate_limit, GET …/repos/OWNER/rate_limit, is a charged read like any other. It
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

// rateLimitPath is the path of GET /rate_limit under the API base URL api: the path of api, with
// no slash at its end, and /rate_limit after it. An api that is no URL puts it at the root.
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
	counter *Counter
	base    http.RoundTripper
	// rateLimit is the path of GitHub's GET /rate_limit under the client's API root.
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
		// A closed receipt stream sent nothing, so there is no call to count.
		if counted && !span.free && !errors.Is(err, errReceiptStreamClosed) {
			t.counter.count(request, nil, took, span, true, NoLimit, digestBearer(request.Header))
		}
		return response, err
	}
	paid := response.StatusCode != http.StatusNotModified && !span.free
	refusal := isRefusalStatus(response.StatusCode)
	// A 304 Not Modified is not paid, but the accumulator takes it (count).
	if !refusal && (span.free || !counted) {
		return response, nil
	}
	var digest bearerDigest
	if span.quota == nil || response.StatusCode == http.StatusNotModified {
		// A 304 Not Modified is no quota observation, so no arrival was captured for it; the
		// accumulator still takes it under its token's installation (count).
		digest = digestBearer(request.Header)
	} else {
		if span.answered.IsZero() {
			t.counter.captureQuotaArrival(span, request)
		}
		digest = span.quotaDigest
	}
	var kind LimitKind
	if refusal && digest.present {
		// The hold uses the registration before the body peek; count resolves it again.
		kind = t.counter.noteSecondary(digest.sum, response, span.quota != nil)
	}
	if counted && (!span.free || (span.quota != nil && kind != NoLimit)) {
		t.counter.count(request, response, took, span, paid, kind, digest)
	}
	return response, nil
}

// callSpan is where a ReceiptTransport marks, for the CountingTransport outside it, when it sent a
// call and when the call's answer headers arrived, so neither a body that a layer between the two
// reads nor the receipts' own writes count toward the call's duration.
type callSpan struct {
	sent, answered time.Time
	free           bool
	quota          *QuotaObserver
	quotaAt        time.Time
	quotaDigest    bearerDigest
	installation   string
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
		span.installation = held.installation
	}
}

// limitPeek is how much of a refusal's body is read for GitHub's wording of a rate limit: its
// refusal is a short JSON message, and the rest of the body is the caller's whether or not it was
// read.
const limitPeek = 64 << 10

// noteSecondary records the latest secondary limit answered to a registered token, leaving
// the body available for the caller, and answers GitHub's class of the refusal for quota
// telemetry: with observe, it classifies a refusal to a token of no known installation too,
// without creating a hold. Where the counter's accumulator takes holds, it reports a limit that
// extends the installation's held end as a hold of cause secondary_limit.
func (c *Counter) noteSecondary(hash [sha256.Size]byte, response *http.Response, observe bool) LimitKind {
	c.mu.Lock()
	held, registered := c.tokens[hash]
	at := c.now()
	c.mu.Unlock()
	live := registered && held.installationAt(at)
	if !live && !observe {
		return NoLimit
	}
	kind, wait := classifyRefusal(response, at)
	if live && kind == SecondaryLimit {
		until := at.Add(wait)
		c.mu.Lock()
		extends := until.After(c.secondary[held.installation])
		if extends {
			c.secondary[held.installation] = until
		}
		c.mu.Unlock()
		if accumulator := c.accumulator.Load(); extends && accumulator != nil && c.secondaryHolds.Load() {
			// classifyRefusal reads no body of a 429 that leaves primary budget; the hold's detail
			// still carries GitHub's message.
			accumulator.AddHold(held.installation, Hold{
				HoldID: HoldID("installation:"+held.installation, at), ScopeKind: ScopeInstallation, ScopeID: held.installation,
				Stops: StopsAll, StartedAt: at, Until: until, Cause: CauseSecondaryLimit,
				Detail: secondaryDetail(peekBody(response), response.Header.Get("Retry-After")),
			})
		}
	}
	return kind
}

// peekBody uses the answer already buffered by a transport when available. Otherwise it
// reads the first limitPeek bytes and puts them and any read error back for the caller.
func peekBody(response *http.Response) []byte {
	if body, ok := response.Body.(interface{ Bytes() []byte }); ok {
		return body.Bytes()
	}
	if response.Body == nil {
		return nil
	}
	head, err := io.ReadAll(io.LimitReader(response.Body, limitPeek))
	var rest io.Reader = response.Body
	if err != nil {
		// Reading the prefix must not consume a transfer failure: GraphQL keeps the bytes it
		// received and their price beside that same error.
		rest = peekReadError{err}
	}
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), rest), response.Body}
	if err != nil {
		return nil
	}
	return head
}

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

// count counts one call to request that took took (Transport): the answer response, or no answer
// where response is nil, to the bearer token digest names. The call is the installation's of the
// registered installation token it carries (an App JWT that RegisterApp registered, or a user
// token that RegisterUser registered, is none), else the App's where the App's JWT signed it
// (WithApp), else None's. A paid answer to a registered installation token on core or graphql
// moves that installation's window (countWindow), and a paid answer to the App counts among the
// App's calls (AppJWT); no window is held for the App or for None, so neither counts GraphQL
// points. The recorder is told of a paid call after the lock is let go, so a slow recorder holds up
// no other call's count. An answer of 304 Not Modified, which GitHub charges nothing for, is not
// paid: it moves no window, counts among no App's calls and is told to no recorder: only the
// accumulator takes it (SetAccumulator). Where span carries a quota observer, a paid answer's
// window and a refusal of class kind are observed; a refusal on a free path (GET /rate_limit) is
// counted for that observer alone.
func (c *Counter) count(request *http.Request, response *http.Response, took time.Duration, span *callSpan, paid bool, kind LimitKind, digest bearerDigest) {
	ctx := request.Context()
	call := Call{Installation: None, Resource: None, Caller: CallerOf(ctx), StatusClass: StatusError, Duration: took}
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
	c.mu.Lock()
	now := c.now()
	held, registered := c.tokens[digest.sum]
	switch {
	case digest.present && registered && held.installationAt(now):
		call.Installation = held.installation
		if paid && headers != nil && (call.Resource == Core || call.Resource == GraphQL) {
			call.Points = c.countWindow(held.installation, call.Resource, call.Caller, answer, now)
		}
	case app != "":
		call.Installation = app
		if paid && headers != nil {
			c.appJWT[call.Caller]++
		}
	}
	c.mu.Unlock()
	var source QuotaSource
	// A 304 Not Modified is no quota observation.
	observe := span.quota != nil && digest.present && response != nil && response.StatusCode != http.StatusNotModified
	if observe {
		source = quotaSource(span.installation, call.Resource)
		if paid {
			span.quota.observeWindow(source, answer, headers, span.quotaAt)
		}
	}
	if paid {
		if call.Caller == Other {
			// An explicit WithCaller(ctx, Other) is tagged.
			if caller, _ := ctx.Value(callerKey{}).(string); caller == "" {
				c.reportUntagged(request, call.Installation)
			}
		}
		if record := c.recorder.Load(); record != nil {
			(*record)(call)
		}
	}
	if observe {
		span.quota.observeCounterRefusal(request, response, source, kind, span.quotaAt)
	}
	// A refusal on a free path, counted for the quota observer alone, is no call the accumulator
	// takes: GET /rate_limit is taken no more than it is counted.
	if accumulator := c.accumulator.Load(); accumulator != nil && !span.free {
		accumulator.Record(call)
	}
}

// countWindow counts an answer to one of installation's registered tokens on its resource's
// window, core or graphql, under kind, and answers the GraphQL points it measured. The caller
// holds c.mu. A graphql answer the window takes costs the rise of its used count over the largest
// that the window's earlier counted answers named, never over a reading's (Observe): a reading
// holds every holder's points, among them those of an answer GitHub charged before the reading and
// answered after it, whose cost a rise from the reading would leave out. An answer with none of
// those counts before it, the first of a window among them, has nothing to rise from: its whole
// used count, which includes its own cost, goes to the window's point bound, and it measures
// nothing.
func (c *Counter) countWindow(installation, resource, kind string, answer Bucket, now time.Time) int {
	counts, accepted := c.observe(installation, resource, answer, now)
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

// statusClass is the class of an answer of status: 2xx, 3xx, 4xx or 5xx, an answer below 300
// being 2xx.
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

// observe holds one installation's counter to its established hour until that hour ends.
// The caller holds c.mu. Missing resets retain the held window, as headers without one do.
func (c *Counter) observe(installation, resource string, bucket Bucket, now time.Time) (*counted, bool) {
	key := window{installation: installation, counter: resource}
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
	counts.used = max(counts.used, bucket.Used)
	if bucket.Limit > 0 {
		counts.limit = bucket.Limit
	}
	return counts, true
}

// Observe returns the largest used count in the accepted answer's window, with that answer's
// reset so its last-minute reading is scheduled there. An idle answer moves no window and
// returns the held counter when live, else itself. A non-idle conflict returns the held
// counter and a diagnostic, which a reader logs separately from its normal reading.
func (c *Counter) Observe(installation, resource string, bucket Bucket) (Bucket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts, accepted := c.observe(installation, resource, bucket, c.now())
	if counts == nil {
		return bucket, nil
	}
	held := Bucket{Used: counts.used, Limit: counts.limit, Reset: counts.reset}
	if !accepted {
		return held, fmt.Errorf("conflicting %s rate reading: reset %s does not match established reset %s",
			resource, bucket.Reset.UTC().Format(time.RFC3339), counts.reset.UTC().Format(time.RFC3339))
	}
	if bucket.Used > 0 && !bucket.Reset.IsZero() {
		held.Reset = bucket.Reset
	}
	return held, nil
}

// WriteConflict logs the reading's conflicting answer and identity, without marking the normal
// reading as failed. The raw counter values remain evidence even when the held window is lower.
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

// bearer is the token an Authorization header carries under the two schemes GitHub reads an
// installation token from, "Bearer" and "token".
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

// epoch is an X-RateLimit-Reset value, an epoch second, as a time.
func epoch(value string) (time.Time, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0).UTC(), true
}

// Own is installation's own counts on each counter by caller kind in its established window:
// empty, never nil, for a counter with no call counted, and for one whose reset has passed with
// no call counted since.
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

// established is installation's window on counter, nil where none is held or its reset has
// passed. The caller holds c.mu.
func (c *Counter) established(installation, counter string) *counted {
	counts := c.counts[window{installation: installation, counter: counter}]
	if counts == nil || (!counts.reset.IsZero() && !c.now().Before(counts.reset)) {
		return nil
	}
	return counts
}

// OwnWithPoints is Own, the GraphQL points installation's own calls measured in its established
// GraphQL window by caller kind, and the point bound of those it could not measure (Transport),
// all four read under one lock, so the points are those of the calls the GraphQL counts hold. The
// points and the bound are each empty, never nil, where none was counted, and where the window's
// reset has passed with none counted since. Only a registered installation token's answers hold a
// window, so the App's installation, app-<id>, and None always answer empty.
func (c *Counter) OwnWithPoints(installation string) (core, graphql, points, bound map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	points, bound = map[string]int{}, map[string]int{}
	if counts := c.established(installation, GraphQL); counts != nil {
		maps.Copy(points, counts.points)
		maps.Copy(bound, counts.bound)
	}
	return c.own(installation, Core), c.own(installation, GraphQL), points, bound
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
// reset, and the program's own calls on it by caller kind (Counter.Own).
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
	Program, Process, Project string // "daemon" or "dispatch"; os.Hostname(); the daemon's project key, "" for Dispatch
	AppID, AppSlug            string
	Owner, InstallationID     string
	Installations             int               // how many installations GET /app/installations listed for the App
	Permissions               map[string]string // the installation's permissions as GET /app/installations answered them to the App's JWT
	BeforeReset               bool              // the reading in the last minute before a reset
	Core, GraphQL             Bucket
	GraphQLPoints             map[string]int // the GraphQL points the program's own calls measured in the window, by caller kind (Counter.OwnWithPoints); nil writes none
	GraphQLPointsBound        map[string]int // the point bound of the program's own GraphQL calls it could not measure in the window, by caller kind (Counter.OwnWithPoints); nil writes none
	AppJWT                    map[string]int // the program's calls under the App's JWT since it started, by caller kind (Counter.AppJWT); nil writes none
	Error                     string         // set on a failed reading, which then carries no Bucket
}

// processStartedAt is when this process started, in RFC 3339 with nanoseconds: when the program
// initialized this package, before its main ran. Every line Write and WriteConflict log names it,
// since a host name alone is no run: a pod or a daemon restarted under the same name counts its
// own calls from zero again, and a reader that splits the lines by (process, process_started_at)
// never adds one run's counts to another's.
var processStartedAt = time.Now().UTC().Format(time.RFC3339Nano)

// Write logs r as one record at info, Msg its message: the program, the process and when it
// started (processStartedAt), the project, the App's id and slug, the installation's owner and
// id, how many installations the App's list held, the installation's permissions as the list
// named them, whether it is the reading before a reset, and each counter's used count, limit,
// reset (RFC 3339) and own counts by caller kind. Optional GraphQL point fields carry measured
// points (graphql_points_own) and a bound for unmeasured points (graphql_points_bound), by kind.
// A failed reading carries its error instead of the counters and their
// points, held to ErrorLimit bytes (errorText), so a pass still writes a line for each
// installation it reads; it names the installation's permissions all the same, since the list named
// them whatever the reading did after it. A line that names no installation, a failed or empty
// list's, names no permissions; one that does names them as an object, {} where the list named
// none. Where AppJWT is set, every line ends with app_jwt_own, the program's calls under the App's
// JWT by caller kind, a failed one's too, since those calls are the App's and not the
// installation's.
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

// ErrorLimit is the most bytes a line's error holds, as a recorded GitHub read's cause does
// (Dispatch's github_read_attempts). A refusal's error carries GitHub's whole body, up to a
// megabyte, and a log store cuts a line that long short or drops it (Cloud Logging at 256 KiB).
const ErrorLimit = 1024

// errorText is value as valid UTF-8, each invalid byte U+FFFD, and where that is longer than
// ErrorLimit bytes, its head cut at a whole character and ended with " … (cut from <n> bytes)", n
// being the valid text's length, the whole inside the limit, so a reader sees that it was cut and
// by how much.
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

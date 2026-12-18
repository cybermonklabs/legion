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
// whatever signs it and whatever budget GitHub names, for a program's metrics.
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
	"slices"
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

// ResetDrift bounds how far an answer's reset may lie from a live window's first reset for the
// answer to be that window's. GitHub keeps several counters of one installation at once, the
// endpoint choosing which one charges a call, each with its own window and reset, so an answer
// whose reset lies within ResetDrift of no live window's first reset opens a window of its own.
// One counter's reset was seen 124 s apart between two processes.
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
// Counter's Transport counts each answer to one under the installation app-<app>, whether or not
// RegisterApp registered the JWT, and among the App's calls (AppJWT). GitHub charges those calls
// to no installation, so no installation's window takes them.
func WithApp(ctx context.Context, app string) context.Context {
	return context.WithValue(ctx, appKey{}, "app-"+app)
}

// Call is one call to GitHub as a Counter tells its recorder of it (SetRecorder): Installation is
// the installation of the registered installation token it carried, app-<id> for a call the App's
// JWT signed (WithApp), and None for any other; Resource is the budget the answer's
// X-RateLimit-Resource names, None where it names none or there was no answer; Caller is the
// caller kind (CallerOf);
// StatusClass is the answer's 2xx, 3xx, 4xx or 5xx, or StatusError; Duration is the time from the
// request to the answer's headers, or to the transport's error; and Points is the GraphQL points
// the answer's rise measured (Transport), zero for any other, an answer the point bound takes
// among them.
type Call struct {
	Installation, Resource, Caller, StatusClass string
	Duration                                    time.Duration
	Points                                      int
}

// tokenLife is how long a registration names its token's installation: past the hour GitHub gives
// an installation token, so a token is counted for the whole of its life, and no registration of
// a token that can no longer call GitHub is kept beyond it.
const tokenLife = 2 * time.Hour

// rateLimitPaths are GitHub's GET /rate_limit at its API root and at a GitHub Enterprise Server's,
// whose REST root is /api/v3. The endpoint costs nothing (GitHub's rate-limit page: "Calling this
// endpoint does not count against your REST API rate limit"), so no call to it is counted. Only
// these two paths are the endpoint: a repository named rate_limit, GET /repos/OWNER/rate_limit, is
// a charged read like any other.
var rateLimitPaths = map[string]bool{"/rate_limit": true, "/api/v3/rate_limit": true}

// Counter counts the calls a program makes to GitHub. For the installation tokens it registered,
// it counts the calls on each installation's core and GraphQL counters by caller kind, and the
// GraphQL points they cost, measured or bounded, in each live window of each counter as GitHub's
// answers name it (Own, Windows, Snapshot), and notes the secondary limits GitHub answers those
// tokens with (SecondaryUntil). GitHub keeps several windows of one installation's counter at
// once, the endpoint choosing which one charges a call, each with its own used count, limit and
// reset, so a Counter keeps every live window, each until its own reset, and remembers which
// window the last answer of each route of each installation named (LastWindow). It counts the
// calls the App's JWT signs by caller kind since it was made (AppJWT), and tells its recorder of
// every call (SetRecorder). It keeps the SHA-256 of each token it is given, never the token. It is
// the program's own: a secondary limit another program, or another process of the same program,
// met is not in it.
type Counter struct {
	mu     sync.Mutex
	now    func() time.Time
	tokens map[[sha256.Size]byte]registration
	// counts holds each installation's live windows of each counter, in the order they opened.
	counts    map[window][]*counted
	secondary map[string]time.Time
	// routes is the window the last answer of each route of each installation named (LastWindow).
	routes map[routeKey]routeWindow
	// appJWT is the answered calls the App's JWT signed (WithApp) by caller kind, never reset.
	appJWT map[string]int
	// recorder is told of each call (SetRecorder); nil records nothing.
	recorder atomic.Pointer[func(Call)]
	receipts *ReceiptStream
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

// window is one counter of one installation: the key of that counter's live windows.
type window struct {
	installation, counter string
}

// counted is one GitHub window of one counter: its first reset, which bounds the resets that are
// its own (ResetDrift), its latest reset, which ends it, its largest used count and its limit, its
// own calls by caller kind, and for a GraphQL window the largest used count its counted answers
// named (ownUsed), and by caller kind the points their rises measured and the point bound of those
// that had none to rise from, each map nil until it holds a kind.
type counted struct {
	first, reset time.Time
	used, limit  int
	byKind       map[string]int
	ownUsed      int
	points       map[string]int
	bound        map[string]int
}

// routeKey is one route (Route) of one installation, and routeWindow the window the last answer on
// it named: its X-RateLimit-Resource and its X-RateLimit-Reset.
type routeKey struct{ installation, route string }

type routeWindow struct {
	resource string
	reset    time.Time
}

// routeMemory bounds the routes a Counter remembers: a new route past it clears the memory. Route
// names a route by its endpoint, so a process calls a few hundred of them; the bound is for the
// routes Route cannot fold, and its clearing costs at most one more refused call per route.
const routeMemory = 4096

// NewCounter makes an empty Counter.
func NewCounter() *Counter {
	return NewCounterWithClock(time.Now)
}

// NewCounterWithClock makes an empty Counter whose windows and token lifetimes use now.
// A reader using a different clock must give the Counter that same clock.
func NewCounterWithClock(now func() time.Time) *Counter {
	return &Counter{
		now: now, tokens: map[[sha256.Size]byte]registration{}, counts: map[window][]*counted{},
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

// Transport is base, or http.DefaultTransport when base is nil, counting each call to GitHub
// (count): under the installation of the registered installation token its Authorization header
// carries, else app-<id> where the App's JWT signs it (WithApp), else None; under the budget the
// answer's X-RateLimit-Resource names, None where it names none; and under the caller kind of the
// request's context (CallerOf). A call that gets no answer is counted with status class
// StatusError and resource None. Only an answer to a registered installation token on core or
// graphql moves one of that installation's windows, its own counts and its GraphQL points
// (observe): an answer goes to the live window whose first reset lies within ResetDrift of its
// reset, and opens a window of its own where none does and its reset is still ahead, since GitHub
// keeps several windows of one counter at once; each window leaves at its own reset. An answer
// that names no window opens none: an idle answer (X-RateLimit-Used 0) counts in the window its
// reset matches, else in the only live window, and moves none; an answer with no reset counts in
// the only live window; and a non-idle one whose reset has passed counts in none. A GraphQL answer
// costs the rise of its X-RateLimit-Used over the largest used count its window's earlier counted
// answers named (countWindow), none for an equal or a lower count; an answer with no such count
// before it, the first of a window among them, costs none and adds its whole used count to the
// window's point bound (Snapshot). Each answer to a registered installation token that names a
// resource, a reset, and a used count above 0 or no requests remaining (a refusal that names no
// used count among them) is also the window its route last answered on (LastWindow). Neither
// GitHub's GET /rate_limit endpoint (rateLimitPaths), which costs nothing, nor an answer of 304
// Not Modified, which GitHub charges an authenticated request nothing for, is ever counted. It
// also notes each secondary limit GitHub answers a registered installation token with
// (SecondaryUntil). An App JWT registered with RegisterApp is no installation token: its calls are
// counted under the App only where WithApp marks them, and under None otherwise. Nor is a user
// token RegisterUser registered: its calls are counted under None. When a receipt stream is
// installed, every attempt is also recorded on it, apart from these counts (SetReceiptStream):
// Transport is CountingTransport over ReceiptTransport.
func (c *Counter) Transport(base http.RoundTripper) http.RoundTripper {
	return c.CountingTransport(c.ReceiptTransport(base))
}

// CountingTransport is Transport without the receipt stream: it counts each call and notes each
// secondary limit as Transport does, and records no attempt. A client that reads or replaces an
// answer's body under the counter puts ReceiptTransport under that reading and CountingTransport
// outside it, so each answer receipt keeps the time its headers arrived. The duration it counts
// runs to the answer's headers where a ReceiptTransport under it marks them (callSpan), and else
// to the answer of the transport it wraps.
func (c *Counter) CountingTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return countingTransport{counter: c, base: base}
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
}

func (t countingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	span := &callSpan{}
	request = request.WithContext(context.WithValue(request.Context(), callSpanKey{}, span))
	sent := time.Now()
	response, err := t.base.RoundTrip(request)
	took := time.Since(sent)
	if !span.answered.IsZero() {
		took = span.answered.Sub(span.sent)
	}
	free := rateLimitPaths[request.URL.Path]
	if err != nil {
		// A closed receipt stream sent nothing, so there is no call to count.
		if !free && !errors.Is(err, errReceiptStreamClosed) {
			t.counter.count(request, 0, nil, took)
		}
		return response, err
	}
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
		t.counter.noteSecondary(request, response)
	}
	if response.StatusCode != http.StatusNotModified && !free {
		t.counter.count(request, response.StatusCode, response.Header, took)
	}
	return response, nil
}

// callSpan is where a ReceiptTransport marks, for the CountingTransport outside it, when it sent a
// call and when the call's answer headers arrived, so neither a body that a layer between the two
// reads nor the receipts' own writes count toward the call's duration.
type callSpan struct{ sent, answered time.Time }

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
	}
	attempt.answered(request, response, err)
	return response, err
}

// limitPeek is how much of a refusal's body is read for GitHub's wording of a rate limit: its
// refusal is a short JSON message, and the rest of the body is the caller's whether or not it was
// read.
const limitPeek = 64 << 10

// longestSecondaryWait bounds the wait a secondary limit is noted for. GitHub counts its limits
// within the hour, so an answer asking for longer is read as an hour, never as no wait.
const longestSecondaryWait = time.Hour

// secondaryWording is what GitHub's secondary limit says in its refusal's message: "You have
// exceeded a secondary rate limit", and the older wording of the same limit, "You have triggered
// an abuse detection mechanism". GitHub writes those sentences for nothing else.
var secondaryWording = []string{"secondary rate limit", "abuse detection mechanism"}

// NamesSecondaryLimit reports whether body, a refusal's message, names GitHub's secondary limit in
// any letter case (secondaryWording). A 403 or 429 with no requests remaining whose body names it
// is a secondary limit that happens to meet a spent counter, not the primary limit of that
// counter's window.
func NamesSecondaryLimit(body []byte) bool {
	for _, wording := range secondaryWording {
		if ContainsFold(body, wording) {
			return true
		}
	}
	return false
}

// noteSecondary notes the secondary limit GitHub answered request with, a 403 or 429 refusal,
// under the installation of the registered token it carries, as GitHub's REST documentation
// describes one: a refusal whose message names the secondary limit, whatever
// X-RateLimit-Remaining says, as GitHub's own client (octokit's throttling plugin) reads it first;
// else, with requests remaining (X-RateLimit-Remaining is not 0), one that carries Retry-After, is
// a 429, or whose message names a rate limit. A refusal with no requests remaining and no such
// message is the primary limit, whose refusal still names the spent counter, and is not noted; a
// 403 that is none of these is GitHub refusing that request, not limiting the installation. The
// wait is Retry-After's, in seconds or as an HTTP date, else the minute GitHub asks for when it
// gives none, bounded by longestSecondaryWait, and the end noted is the latest any answer asked
// for. The head of the body is read for the message and put back whole for the caller.
func (c *Counter) noteSecondary(request *http.Request, response *http.Response) {
	token, ok := bearer(request.Header.Get("Authorization"))
	if !ok {
		return
	}
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	held, registered := c.tokens[hash]
	at := c.now()
	c.mu.Unlock()
	if !registered || held.credential != "" || at.Sub(held.at) > tokenLife {
		return
	}
	message := peekBody(response)
	named := NamesSecondaryLimit(message)
	retryAfter := response.Header.Get("Retry-After")
	switch {
	case named:
	case response.Header.Get("X-RateLimit-Remaining") == "0":
		return
	case retryAfter == "" && response.StatusCode == http.StatusForbidden && !ContainsFold(message, "rate limit"):
		return
	}
	until := at.Add(secondaryWait(retryAfter, at))
	c.mu.Lock()
	defer c.mu.Unlock()
	if until.After(c.secondary[held.installation]) {
		c.secondary[held.installation] = until
	}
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

// secondaryWait is the wait a secondary limit asked for at at: Retry-After's seconds, or its HTTP
// date, else a minute, bounded by longestSecondaryWait.
func secondaryWait(retryAfter string, at time.Time) time.Duration {
	wait := time.Minute
	if seconds, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && seconds >= 0 {
		wait = time.Duration(seconds) * time.Second
	} else if date, err := http.ParseTime(retryAfter); err == nil {
		wait = date.Sub(at)
	}
	return min(max(wait, 0), longestSecondaryWait)
}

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

// count counts one call to request that took took (Transport): an answer of status with headers,
// or no answer where headers is nil. The call is the installation's of the registered
// installation token it carries (an App JWT that RegisterApp registered, or a user token that
// RegisterUser registered, is none), else the App's where the App's JWT signed it (WithApp), else
// None's. An answer to a registered installation token on core or graphql moves one of that
// installation's windows (countWindow), and one that names a resource, a reset, and a used count
// above 0 or no requests remaining is the window its route last answered on (LastWindow); an
// answer to the App counts among the App's calls (AppJWT); no window is held for the App or for
// None, so neither counts GraphQL points. The recorder is told of the call after the lock is let
// go, so a slow recorder holds up no other call's count.
func (c *Counter) count(request *http.Request, status int, headers http.Header, took time.Duration) {
	ctx := request.Context()
	if !Counted(ctx) {
		return
	}
	call := Call{Installation: None, Resource: None, Caller: CallerOf(ctx), StatusClass: StatusError, Duration: took}
	var answer Bucket
	if headers != nil {
		call.StatusClass = statusClass(status)
		if resource := headers.Get("X-RateLimit-Resource"); resource != "" {
			call.Resource = resource
		}
		// Zero when the answer names no reset, which opens no window (observe).
		answer.Reset, _ = epoch(headers.Get("X-RateLimit-Reset"))
		used, err := strconv.Atoi(headers.Get("X-RateLimit-Used"))
		if err != nil {
			used = -1 // An absent used header does not identify GitHub's explicit idle answer.
		}
		answer.Used = used
		answer.Limit, _ = strconv.Atoi(headers.Get("X-RateLimit-Limit"))
	}
	app, _ := ctx.Value(appKey{}).(string)
	// Hashed before the lock, so a count holds it for the map reads alone. A spent window (no
	// requests remaining) names its window as a call that used it does, so a refusal that carries no
	// X-RateLimit-Used still teaches its route the window that refused; only such an answer needs
	// its route.
	token, bearing := bearer(request.Header.Get("Authorization"))
	names := headers != nil && call.Resource != None && !answer.Reset.IsZero() && (answer.Used > 0 || headers.Get("X-RateLimit-Remaining") == "0")
	var hash [sha256.Size]byte
	var route string
	if bearing {
		hash = sha256.Sum256([]byte(token))
		if names {
			route = Route(request.Method, request.URL.EscapedPath())
		}
	}
	c.mu.Lock()
	now := c.now()
	held, registered := c.tokens[hash]
	switch {
	case bearing && registered && held.credential == "" && now.Sub(held.at) <= tokenLife:
		call.Installation = held.installation
		if headers != nil && (call.Resource == Core || call.Resource == GraphQL) {
			call.Points = c.countWindow(held.installation, call.Resource, call.Caller, answer, now)
		}
		if names {
			c.noteRoute(routeKey{installation: held.installation, route: route}, routeWindow{resource: call.Resource, reset: answer.Reset})
		}
	case app != "":
		call.Installation = app
		if headers != nil {
			c.appJWT[call.Caller]++
		}
	}
	c.mu.Unlock()
	if record := c.recorder.Load(); record != nil {
		(*record)(call)
	}
}

// noteRoute remembers that the last answer on key named window. A new key that would take the
// memory past routeMemory clears it first. The caller holds c.mu.
func (c *Counter) noteRoute(key routeKey, named routeWindow) {
	if _, known := c.routes[key]; !known && len(c.routes) >= routeMemory {
		clear(c.routes)
	}
	c.routes[key] = named
}

// LastWindow is the window the last answer on route (Route) of installation named: its
// X-RateLimit-Resource and its X-RateLimit-Reset. Only an answer to one of installation's
// registered tokens that the Counter counted, naming a resource, a reset, and a used count above 0
// or no requests remaining (a refusal that names no used count among them), names one: an idle
// answer, a 304 and GET /rate_limit leave the route's window as it was, and ok is false for a route
// no such answer has named since the Counter was made or since its memory was last cleared
// (routeMemory). GitHub names the window an endpoint charges only in its answer, so this is all a
// caller can know before its next call of which window that call lands on.
func (c *Counter) LastWindow(installation, route string) (resource string, reset time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	named, ok := c.routes[routeKey{installation: installation, route: route}]
	return named.resource, named.reset, ok
}

// countWindow counts an answer to one of installation's registered tokens in the window of its
// resource's counter, core or graphql, that observe takes it into, under kind, and answers the
// GraphQL points it measured. The caller holds c.mu. A graphql answer costs the rise of its used
// count over the largest that its window's earlier counted answers named, never over a reading's
// (Observe): a reading holds every holder's points, among them those of an answer GitHub charged
// before the reading and answered after it, whose cost a rise from the reading would leave out.
// An answer with none of those counts before it in its window, the one that opened the window
// among them, has nothing to rise from: its whole used count, which includes its own cost, goes
// to the window's point bound, and it measures nothing. A core answer costs no points.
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

// observe takes one answer of installation's resource counter, read at now, into the window it
// names. It answers that window (nil where the answer counts in none) and whether the answer
// counts. The caller holds c.mu.
//
// GitHub keeps several windows of one counter at once, the endpoint choosing which one charges a
// call, so an answer goes to the live window whose first reset lies within ResetDrift of its reset
// (nearest), and opens a window of its own where none does and its reset is still ahead. An answer
// that names no window opens none: an idle answer (used 0) moves nothing and counts in the window
// its reset matches, else in the only live window, else in none; an answer with no reset counts in
// the only live window, else in none; and a non-idle answer whose reset has passed counts in none.
func (c *Counter) observe(installation, resource string, answer Bucket, now time.Time) (w *counted, accepted bool) {
	key := window{installation: installation, counter: resource}
	live := c.live(key, now)
	switch {
	case answer.Used == 0: // idle: moves nothing, opens nothing
		if w = nearest(live, answer.Reset); w == nil && len(live) == 1 {
			w = live[0]
		}
		return w, true
	case answer.Reset.IsZero(): // no reset: only the one live window takes it
		if len(live) != 1 {
			return nil, false
		}
		w = live[0]
	case !answer.Reset.After(now):
		return nil, false
	default:
		if w = nearest(live, answer.Reset); w == nil {
			w = &counted{first: answer.Reset, byKind: map[string]int{}}
			c.counts[key] = append(live, w)
		}
		if answer.Reset.After(w.reset) {
			w.reset = answer.Reset
		}
	}
	w.used = max(w.used, answer.Used)
	if answer.Limit > 0 {
		w.limit = answer.Limit
	}
	return w, true
}

// live is key's windows whose reset is still ahead of now, in the order they opened. It drops
// every other window from the Counter, so a window leaves at its own reset. The caller holds c.mu.
func (c *Counter) live(key window, now time.Time) []*counted {
	windows := c.counts[key]
	kept := windows[:0]
	for _, w := range windows {
		if w.reset.After(now) {
			kept = append(kept, w)
		}
	}
	clear(windows[len(kept):])
	if len(kept) == 0 {
		delete(c.counts, key)
		return nil
	}
	c.counts[key] = kept
	return kept
}

// nearest is the window of live whose first reset lies within ResetDrift of reset either way, the
// nearest where two do and the earlier first reset on a tie; nil for a zero reset or no such
// window.
func nearest(live []*counted, reset time.Time) *counted {
	if reset.IsZero() {
		return nil
	}
	var best *counted
	var bestDistance time.Duration
	for _, w := range live {
		distance := w.first.Sub(reset).Abs()
		if distance > ResetDrift {
			continue
		}
		if best == nil || distance < bestDistance || (distance == bestDistance && w.first.Before(best.first)) {
			best, bestDistance = w, distance
		}
	}
	return best
}

// Observe takes a reading's answer of installation's resource counter into the window it names
// (observe), as Transport takes any answer, and answers that window as the reading reports it: its
// largest used count, its limit, and the answer's own reset where the answer is non-idle and names
// one, so the reading's last-minute pass is scheduled there, else the window's reset. An idle
// answer that matches no window answers itself. Its only error is an answer that counts in no
// window: a reset that has passed, or no reset while other than one window is live.
func (c *Counter) Observe(installation, resource string, bucket Bucket) (Bucket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts, accepted := c.observe(installation, resource, bucket, c.now())
	if !accepted {
		return bucket, fmt.Errorf("%s rate reading names reset %s, which has passed, or no reset while %d windows are live",
			resource, bucket.Reset.UTC().Format(time.RFC3339), len(c.counts[window{installation: installation, counter: resource}]))
	}
	if counts == nil {
		return bucket, nil
	}
	held := Bucket{Used: counts.used, Limit: counts.limit, Reset: counts.reset}
	if bucket.Used > 0 && !bucket.Reset.IsZero() {
		held.Reset = bucket.Reset
	}
	return held, nil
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

// epoch is an X-RateLimit-Reset value, an epoch second, as a time.
func epoch(value string) (time.Time, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0).UTC(), true
}

// Own is installation's own counts on each counter by caller kind, summed over every live window of
// that counter (Windows): empty, never nil, for a counter with no call counted in a live window.
func (c *Counter) Own(installation string) (core, graphql map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.own(installation, Core), c.own(installation, GraphQL)
}

// own is installation's own counts on counter, summed over its live windows. The caller holds
// c.mu.
func (c *Counter) own(installation, counter string) map[string]int {
	sum := map[string]int{}
	for _, w := range c.live(window{installation: installation, counter: counter}, c.now()) {
		for kind, calls := range w.byKind {
			sum[kind] += calls
		}
	}
	return sum
}

// points is the GraphQL points installation's own calls measured, and the point bound of those it
// could not measure, each by caller kind and summed over its live GraphQL windows at now: each
// empty, never nil, where no live window holds any. The caller holds c.mu.
func (c *Counter) points(installation string, now time.Time) (points, bound map[string]int) {
	points, bound = map[string]int{}, map[string]int{}
	for _, w := range c.live(window{installation: installation, counter: GraphQL}, now) {
		for kind, spent := range w.points {
			points[kind] += spent
		}
		for kind, spent := range w.bound {
			bound[kind] += spent
		}
	}
	return points, bound
}

// Windows is each live window of installation's counter, core or graphql, ordered by reset: its
// largest used count, its limit, its latest reset and the process's own calls in it by caller kind
// (a copy). It is empty, never nil, where no window is live. Own is the sum of their own counts.
func (c *Counter) Windows(installation, counter string) []Bucket {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.windows(installation, counter, c.now())
}

// windows is Windows with the lock held by the caller.
func (c *Counter) windows(installation, counter string, now time.Time) []Bucket {
	live := c.live(window{installation: installation, counter: counter}, now)
	windows := make([]Bucket, 0, len(live))
	for _, w := range live {
		windows = append(windows, Bucket{Used: w.used, Limit: w.limit, Reset: w.reset, Own: maps.Clone(w.byKind), first: w.first})
	}
	slices.SortStableFunc(windows, func(a, b Bucket) int { return a.Reset.Compare(b.Reset) })
	return windows
}

// Snapshot is installation's live windows of each counter (Windows), and the GraphQL points its own
// calls measured and the point bound of those it could not measure in those GraphQL windows by
// caller kind (Transport), all read under one lock and at one moment, so a reading line's own
// counts, summed from these windows, are exactly the sums of the windows it writes beside them, and
// its points and bound are those of the calls they hold: no call counted between two reads can be
// in one and not the other. Each is empty, never nil, where none is. Only a registered installation
// token's answers hold a window, so the App's installation, app-<id>, and None always answer empty.
func (c *Counter) Snapshot(installation string) (core, graphql []Bucket, points, bound map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	points, bound = c.points(installation, now)
	return c.windows(installation, Core, now), c.windows(installation, GraphQL, now), points, bound
}

// OwnOf is the own calls by caller kind summed over windows, as Own sums a counter's live windows:
// empty, never nil, where they hold none.
func OwnOf(windows []Bucket) map[string]int {
	sum := map[string]int{}
	for _, w := range windows {
		for kind, calls := range w.Own {
			sum[kind] += calls
		}
	}
	return sum
}

// MintRoute is the route (Route) of an installation token's mint, which the App's JWT signs.
const MintRoute = "POST /app/installations/{id}/access_tokens"

// enterpriseRoot is a GitHub Enterprise Server's REST root, which Route leaves out, as
// rateLimitPaths names it.
const enterpriseRoot = "/api/v3"

// idAfter are the path segments whose next segment Route replaces with {id}: an id, a number, a
// login or a name of the kind the segment names.
var idAfter = map[string]bool{
	"installations": true, "deliveries": true, "pulls": true, "issues": true, "runs": true, "attempts": true,
	"jobs": true, "artifacts": true, "check-runs": true, "check-suites": true, "commits": true, "blobs": true,
	"trees": true, "workflows": true, "statuses": true, "reviews": true, "comments": true, "collaborators": true,
	"users": true, "labels": true, "assignees": true, "events": true, "hooks": true, "releases": true,
	"deployments": true, "environments": true, "milestones": true, "teams": true, "members": true,
}

// refAfter are the path segments after which the rest of the path is a git ref or a range of
// refs, which Route replaces whole with {ref}: a branch name keeps its slashes, so where it ends
// cannot be read, and GET /repos/OWNER/REPO/branches/NAME/protection is the route of
// /branches/{ref}.
var refAfter = map[string]bool{"heads": true, "branches": true, "ref": true, "refs": true, "compare": true}

// Route is the route of a call of method on path, the key under which a Counter remembers the
// window a call's answer named (LastWindow): the method and the path, with a GitHub Enterprise
// Server's /api/v3 root left out and every part that names one item replaced, so the calls of one
// endpoint share one route whatever repository, issue, review, user or branch they name. GitHub
// chooses the window that charges a call by its endpoint. An installation token's mint is
// MintRoute. Under /repos the owner and the repository are {owner} and {repo}; a repository's
// contents path is {path}; the rest of the path after heads, branches, ref, refs or compare is
// {ref}; the segment after one of idAfter is {id}; and any other segment of digits alone, or of 40
// or 64 hexadecimal digits (a commit), is {id}. Query strings and trailing slashes are left out,
// and each escaped segment is canonicalized without turning an escaped slash into a path
// separator.
func Route(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	path = strings.TrimRight(path, "/")
	if rest, ok := strings.CutPrefix(path, enterpriseRoot); ok && (rest == "" || rest[0] == '/') {
		path = rest
	}
	if path == "" {
		path = "/"
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.Contains(part, "%") {
			if decoded, err := url.PathUnescape(part); err == nil {
				parts[i] = url.PathEscape(decoded)
			}
		}
	}
	if method == http.MethodPost && len(parts) == 5 && parts[1] == "app" && parts[2] == "installations" && parts[3] != "" && parts[4] == "access_tokens" {
		return MintRoute
	}
	start := 1
	if len(parts) > 3 && parts[1] == "repos" {
		parts[2], parts[3] = "{owner}", "{repo}"
		start = 4
	}
	for i := start; i < len(parts); i++ {
		if i+1 < len(parts) {
			switch segment := parts[i]; {
			case segment == "contents":
				parts = append(parts[:i+1], "{path}")
				return method + " " + strings.Join(parts, "/")
			case refAfter[segment]:
				parts = append(parts[:i+1], "{ref}")
				return method + " " + strings.Join(parts, "/")
			case idAfter[segment]:
				i++
				parts[i] = "{id}"
				continue
			}
		}
		if isItemID(parts[i]) {
			parts[i] = "{id}"
		}
	}
	return method + " " + strings.Join(parts, "/")
}

// isItemID is whether segment is a number or a commit's hash, 40 or 64 hexadecimal digits.
func isItemID(segment string) bool {
	if segment == "" {
		return false
	}
	digits, hex := true, len(segment) == 40 || len(segment) == 64
	for _, r := range segment {
		digits = digits && r >= '0' && r <= '9'
		hex = hex && (r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F')
	}
	return digits || hex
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
	// first identifies a Counter window across reset drift for Resets. Header-only buckets
	// have no identity and are matched by their reset.
	first time.Time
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
	Core, GraphQL             Bucket            // as the reading's own answer named each counter, Own summed over every live window
	CoreWindows               []Bucket          // each live window of the core counter (Counter.Windows); nil writes []
	GraphQLWindows            []Bucket          // each live window of the GraphQL counter (Counter.Windows); nil writes []
	GraphQLPoints             map[string]int    // the GraphQL points the program's own calls measured in the live windows, by caller kind (Counter.Snapshot); nil writes none
	GraphQLPointsBound        map[string]int    // the point bound of the program's own GraphQL calls it could not measure in the live windows, by caller kind (Counter.Snapshot); nil writes none
	AppJWT                    map[string]int    // the program's calls under the App's JWT since it started, by caller kind (Counter.AppJWT); nil writes none
	Error                     string            // set on a failed reading, which then carries no Bucket
}

// Write logs r as one record at info, Msg its message: the program, the process, the project, the
// App's id and slug, the installation's owner and id, how many installations the App's list held,
// the installation's permissions as the list named them, whether it is the reading before a reset,
// then for each counter its used count, limit and reset (RFC 3339) as the reading's own answer
// named them, its own counts by caller kind summed over every live window, and each live window
// apart (core_windows, graphql_windows: used, limit, reset and own, ordered by reset, [] where none
// is live), and where GraphQLPoints is set, graphql_points_own, the GraphQL points those own calls
// measured, and where GraphQLPointsBound is set, graphql_points_bound, the point bound of those it
// could not measure, each by caller kind. A failed reading carries its error instead of the
// counters, their windows and their points, held to ErrorLimit bytes (errorText), so a pass still
// writes a line for each installation it reads; it names the installation's permissions all the
// same, since the list named them whatever the reading did after it. A line that names no
// installation, a failed or empty list's, names no permissions; one that does names them as an
// object, {} where the list named none. Where AppJWT is set, every line ends with app_jwt_own, the
// program's calls under the App's JWT by caller kind, a failed one's too, since those calls are the
// App's and not the installation's.
func Write(log *slog.Logger, r Reading) {
	attrs := []slog.Attr{
		slog.String("program", r.Program),
		slog.String("process", r.Process),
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

// windowLine is one window as a reading line writes it (core_windows, graphql_windows).
type windowLine struct {
	Used  int            `json:"used"`
	Limit int            `json:"limit"`
	Reset string         `json:"reset"`
	Own   map[string]int `json:"own"`
}

// windowsOf is windows as a reading line writes them: each window's used count, limit, reset (RFC
// 3339) and own counts ({} where it has none), and [] for none.
func windowsOf(windows []Bucket) []windowLine {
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

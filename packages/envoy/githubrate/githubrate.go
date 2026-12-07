// Package githubrate is the GitHub rate reading the Legion daemon, Dispatch and the secrets broker
// (cipherd) each log: one JSON line, github_rate_reading, for each installation of a GitHub App,
// with the used count, the limit and the reset of the installation's REST core counter and its
// GraphQL counter, the count of the program's own calls on each counter since that counter's last
// reset, by caller kind, and the content writes among those calls (ContentWrite): REST POST,
// PATCH, PUT and DELETE, and GraphQL mutations.
//
// GitHub budgets each installation, not each program, and gives no breakdown by caller. Its used
// counts are REST requests or GraphQL points; the own counts are answered calls (Counter), a 304
// Not Modified, which GitHub does not charge, aside. A GraphQL call can cost several points, and a
// refused REST call can cost nothing, so subtracting the own counts does not measure the use of
// every other holder. A GraphQL body whose operation the first GraphQLPeek bytes cannot name
// counts as a write, so the count of writes is an upper bound.
//
// A counter's window ends when the clock passes its reset, at a call or at a reading, so an idle
// window ends too. cipherd's Counter keeps each window that ended, with its reset and its final own
// calls and writes, until a line takes it (KeepEndedWindows, Fill), so no call made between the
// last reading and a reset is lost, also where a reading failed; the daemon's and Dispatch's keep
// none. A cipherd line, a Reading with an Incarnation, has a shape of its own (Write): its
// incarnation, its seq and whether it is the stop line, the reset of the window its own counts
// count in, its token requests (mints) and the ended windows it takes, and a failed reading's line
// carries all of those beside its error, in place of GitHub's quota alone. The daemon's and
// Dispatch's lines keep their form, with the two write fields added.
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
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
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

// The headers each of GitHub's answers to an installation token carries its rate limit in: the
// limit of the counter the call was counted on, what is left of it, its reset as an epoch second,
// what it has used, and which counter that is (Core or GraphQL). They are exported so that a
// stand-in that answers as GitHub writes them by these names rather than spelling them again.
const (
	HeaderLimit     = "X-RateLimit-Limit"
	HeaderRemaining = "X-RateLimit-Remaining"
	HeaderReset     = "X-RateLimit-Reset"
	HeaderUsed      = "X-RateLimit-Used"
	HeaderResource  = "X-RateLimit-Resource"
)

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

// graphQLPaths are GitHub's GraphQL endpoint at its API root and at a GitHub Enterprise Server's,
// /api/graphql: a POST to either is a content write only where its operation is a mutation
// (ContentWrite).
var graphQLPaths = map[string]bool{"/graphql": true, "/api/graphql": true}

// GraphQLPeek is how much of a GraphQL request's body ContentWrite reads for the operation it
// runs, and so how much of it the Counter reads before the request is sent: an operation it cannot
// name in that much is a write.
const GraphQLPeek = 64 << 10

// Counter counts the calls a program makes to GitHub with the installation tokens it registered,
// and the content writes among them (ContentWrite), by installation, counter and caller kind,
// since each counter's last reset as GitHub's answers name it, and notes the secondary limits
// GitHub answers those tokens with (SecondaryUntil). It keeps the SHA-256 of each token it is
// given, never the token. It is the program's own: a secondary limit another program, or another
// process of the same program, met is not in it.
type Counter struct {
	mu        sync.Mutex
	now       func() time.Time
	tokens    map[[sha256.Size]byte]registration
	counts    map[window]*counted
	secondary map[string]time.Time
	// keepEnded is whether KeepEndedWindows was called, and ended, by window, each window that
	// ended since Ended or Fill last took them, oldest first, which only such a Counter keeps.
	keepEnded bool
	ended     map[window][]EndedWindow
	// learned has one slot, which observe fills, never waiting, each time it moves a reset later
	// (ResetLearned).
	learned chan struct{}
}

// registration is the installation a token was minted on, and when the Counter was told.
type registration struct {
	installation string
	at           time.Time
}

// window is one counter of one installation.
type window struct {
	installation, counter string
}

// counted is one window's first reset, bounded expiry, calls and the content writes among them by
// caller kind, and largest observed used count, and whether the end of the window, once its reset
// has passed, is noted (end): a window whose reset passed counts no further call.
type counted struct {
	first, reset   time.Time
	used, limit    int
	byKind, writes map[string]int
	ended          bool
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
		secondary: map[string]time.Time{}, ended: map[window][]EndedWindow{}, learned: make(chan struct{}, 1),
	}
}

// KeepEndedWindows makes the Counter keep each window that ends, with its reset and its final own
// calls and writes, until Ended or Fill takes it, as githubmeter's Counter does so that a line
// carries every call made between its installation's last line and a reset. A Counter it is not
// called on keeps none, so nothing builds up in a program that writes no ended window.
func (c *Counter) KeepEndedWindows() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keepEnded = true
}

// ResetLearned is a channel of one slot to which the Counter sends, never waiting, each time an
// answer it reads, a call's or a reading's (Observe), moves a window's reset later, a window's
// first reset among them: a reader that schedules its readings by the resets the Counter holds
// (Next) wakes on it to schedule again. Two moves before the reader takes the first are one send.
func (c *Counter) ResetLearned() <-chan struct{} {
	return c.learned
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
	for held, registered := range c.tokens {
		if now.Sub(registered.at) > tokenLife {
			delete(c.tokens, held)
		}
	}
	c.tokens[hash] = registration{installation: installation, at: now}
}

// Transport is base, or http.DefaultTransport when base is nil, counting each answer to a request
// whose Authorization header carries a registered token, under the counter the answer's
// X-RateLimit-Resource names, core or graphql and no other, and the caller kind of the request's
// context (CallerOf), and counting it as a content write too where the request is one
// (ContentWrite), which it decides before it sends the request. A different reset starts a new
// window only after the held window expires; conflicting non-idle answers are ignored. Idle
// answers count in a live window but move none. A request with no registered token, the App's JWT
// among them, is never counted; neither is GitHub's GET /rate_limit endpoint (rateLimitPaths),
// which costs nothing, nor an answer of 304 Not Modified, which GitHub charges an authenticated
// request nothing for. It also notes each secondary limit GitHub answers a registered token with
// (SecondaryUntil).
func (c *Counter) Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return countingTransport{counter: c, base: base}
}

type countingTransport struct {
	counter *Counter
	base    http.RoundTripper
}

func (t countingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request, write := contentWrite(request)
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return response, err
	}
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
		t.counter.noteSecondary(request, response)
	}
	if response.StatusCode != http.StatusNotModified && !rateLimitPaths[request.URL.Path] {
		t.counter.count(request, response.Header, write)
	}
	return response, nil
}

// contentWrite is whether request is a content write (ContentWrite), and the request to send. For
// a POST to GitHub's GraphQL endpoint that carries a token and a body, it reads the body's first
// GraphQLPeek bytes for the operation, and the request to send is a copy of request whose body is
// those bytes and then the rest, so the whole body is sent; the copy keeps request's GetBody,
// which gives the whole body again for a redirect or a retry. Every other request is sent as it
// is, and its body is not read. A body whose read fails is a write, and the copy sends the same
// failure.
func contentWrite(request *http.Request) (*http.Request, bool) {
	if request.Method != http.MethodPost || !graphQLPaths[request.URL.Path] ||
		request.Body == nil || request.Body == http.NoBody {
		return request, ContentWrite(request.Method, request.URL.Path, nil)
	}
	if _, ok := bearer(request.Header.Get("Authorization")); !ok {
		// No token the Counter can have registered, so no count reads the answer.
		return request, true
	}
	head, body, err := peek(request.Body, GraphQLPeek)
	sent := new(http.Request)
	*sent = *request
	sent.Body = body
	if err != nil {
		return sent, true
	}
	return sent, ContentWrite(request.Method, request.URL.Path, head)
}

// limitPeek is how much of a refusal's body is read for GitHub's wording of a rate limit: its
// refusal is a short JSON message, and the rest of the body is the caller's whether or not it was
// read.
const limitPeek = 64 << 10

// noteSecondary records the latest secondary limit answered to a registered token, leaving
// the body available for the caller.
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
	if !registered || at.Sub(held.at) > tokenLife {
		return
	}
	kind, wait := ClassifyLimit(response.StatusCode, response.Header, peekBody(response), at)
	if kind != SecondaryLimit {
		return
	}
	until := at.Add(wait)
	c.mu.Lock()
	defer c.mu.Unlock()
	if until.After(c.secondary[held.installation]) {
		c.secondary[held.installation] = until
	}
}

// peekBody uses the answer already buffered by a transport when available. Otherwise it
// reads the first limitPeek bytes and puts them back for the caller.
func peekBody(response *http.Response) []byte {
	if body, ok := response.Body.(interface{ Bytes() []byte }); ok {
		return body.Bytes()
	}
	if response.Body == nil {
		return nil
	}
	head, body, err := peek(response.Body, limitPeek)
	response.Body = body
	if err != nil {
		return nil
	}
	return head
}

// peek reads at most limit bytes of body and answers them (head), a body that gives those bytes
// and then the rest of body and closes body, so a caller can still send or read all of it, and the
// read's error.
func peek(body io.ReadCloser, limit int64) (head []byte, rebuilt io.ReadCloser, err error) {
	head, err = io.ReadAll(io.LimitReader(body, limit))
	return head, struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), body), body}, err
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

// count counts one answer, headers, to request (Transport), as a content write too where write.
func (c *Counter) count(request *http.Request, headers http.Header, write bool) {
	token, ok := bearer(request.Header.Get("Authorization"))
	if !ok {
		return
	}
	resource := headers.Get(HeaderResource)
	if resource != Core && resource != GraphQL {
		return
	}
	// Zero when the answer names no reset, which starts no window and keeps the one held.
	reset, _ := epoch(headers.Get(HeaderReset))
	used, err := strconv.Atoi(headers.Get(HeaderUsed))
	if err != nil {
		used = -1 // An absent used header does not identify GitHub's explicit idle answer.
	}
	limit, _ := strconv.Atoi(headers.Get(HeaderLimit))
	kind := CallerOf(request.Context())
	// Hashed before the lock, so a count holds it for the map reads alone.
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.tokens[hash]
	now := c.now()
	if !ok || now.Sub(held.at) > tokenLife {
		return
	}
	counts, accepted := c.observe(held.installation, resource, Bucket{Used: used, Limit: limit, Reset: reset}, now)
	if !accepted || counts == nil {
		return
	}
	counts.byKind[kind]++
	if write {
		counts.writes[kind]++
	}
}

// observe holds one installation's counter to its established hour until that hour ends.
// The caller holds c.mu. Missing resets retain the held window, as headers without one do. A
// window whose reset has passed by now ends here (end) whatever the answer, so its calls go to the
// ended windows a line takes before any answer replaces it.
func (c *Counter) observe(installation, resource string, bucket Bucket, now time.Time) (*counted, bool) {
	key := window{installation: installation, counter: resource}
	counts := c.counts[key]
	c.end(key, counts, now)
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
		counts = &counted{byKind: map[string]int{}, writes: map[string]int{}}
		c.counts[key] = counts
	}
	if counts.first.IsZero() {
		counts.first = bucket.Reset
	}
	if bucket.Reset.After(counts.reset) {
		counts.reset = bucket.Reset
		select {
		case c.learned <- struct{}{}:
		default:
		}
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
	now := c.now()
	return own(c.live(window{installation: installation, counter: Core}, now), calls),
		own(c.live(window{installation: installation, counter: GraphQL}, now), calls)
}

// OwnWrites is installation's content writes on each counter by caller kind in its established
// window (ContentWrite), as Own answers its calls: empty, never nil, for a counter with no write
// counted, and for one whose reset has passed with no write counted since.
func (c *Counter) OwnWrites(installation string) (core, graphql map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	return own(c.live(window{installation: installation, counter: Core}, now), writes),
		own(c.live(window{installation: installation, counter: GraphQL}, now), writes)
}

// OwnCounts is one snapshot of installation's calls and content writes, by caller kind, on core
// and GraphQL: all four maps are read under one lock at one moment, so a reset or a counted write
// cannot put the writes in a different window from the calls. Every map is empty, never nil,
// where that counter has no live counts. It fills Own, OwnWrites and OwnReset alone.
func (c *Counter) OwnCounts(installation string) (core, graphql Bucket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	return ownCounts(c.live(window{installation: installation, counter: Core}, now)),
		ownCounts(c.live(window{installation: installation, counter: GraphQL}, now))
}

// ownCounts is a live window's calls and writes for OwnCounts and Fill. The caller holds c.mu.
func ownCounts(counts *counted) Bucket {
	b := Bucket{Own: own(counts, calls), OwnWrites: own(counts, writes)}
	if len(b.Own) > 0 {
		b.OwnReset = counts.reset
	}
	return b
}

// own is a copy of what pick takes of counts, a window that still counts: its calls (calls) or the
// content writes among them (writes). It is empty, never nil, for nil, a window that no longer
// counts or none. The caller holds c.mu.
func own(counts *counted, pick func(*counted) map[string]int) map[string]int {
	if counts == nil {
		return map[string]int{}
	}
	return maps.Clone(pick(counts))
}

// calls and writes are what own takes of a window: its calls by caller kind, and the content
// writes among them.
func calls(counts *counted) map[string]int  { return counts.byKind }
func writes(counts *counted) map[string]int { return counts.writes }

// Resets is the reset of installation's core and GraphQL windows the Counter holds, as GitHub's
// answers to the counted calls and the readings it observed (Observe) named them, and the zero
// time for a counter whose window it holds none of or whose reset has passed. A reader that
// schedules a reading in the last minute before each reset (Next) reads them again at each
// ResetLearned, since an answer to a call it did not make can teach the Counter one.
func (c *Counter) Resets(installation string) (core, graphql time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	return c.heldReset(window{installation: installation, counter: Core}, now),
		c.heldReset(window{installation: installation, counter: GraphQL}, now)
}

func (c *Counter) heldReset(key window, now time.Time) time.Time {
	if counts := c.live(key, now); counts != nil {
		return counts.reset
	}
	return time.Time{}
}

// live is key's window where it still counts at now, and nil where the Counter holds none or its
// reset has passed. The caller holds c.mu.
func (c *Counter) live(key window, now time.Time) *counted {
	counts := c.counts[key]
	if counts == nil || (!counts.reset.IsZero() && !now.Before(counts.reset)) {
		return nil
	}
	return counts
}

// end notes the end of key's window, counts, where its reset has passed by now and its end is not
// noted yet, and keeps it among the ended windows where the Counter keeps them
// (KeepEndedWindows), with the calls and writes it counted, which no later answer adds to. The
// caller holds c.mu.
func (c *Counter) end(key window, counts *counted, now time.Time) {
	if counts == nil || counts.ended || counts.reset.IsZero() || now.Before(counts.reset) {
		return
	}
	counts.ended = true
	if c.keepEnded {
		c.ended[key] = append(c.ended[key], EndedWindow{Reset: counts.reset, Own: maps.Clone(counts.byKind), OwnWrites: maps.Clone(counts.writes)})
	}
}

// Ended is every window of installation's core and GraphQL counters that ended since the last
// Ended or Fill of the installation, oldest first, each with its reset and its final own calls and
// writes, a window whose reset has passed by now with no call since among them; the Counter
// forgets them. A Counter that does not keep ended windows (KeepEndedWindows) answers none.
func (c *Counter) Ended(installation string) (core, graphql []EndedWindow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	return c.takeEnded(window{installation: installation, counter: Core}, now),
		c.takeEnded(window{installation: installation, counter: GraphQL}, now)
}

// takeEnded is Ended of one window. The caller holds c.mu.
func (c *Counter) takeEnded(key window, now time.Time) []EndedWindow {
	c.end(key, c.counts[key], now)
	ended := c.ended[key]
	delete(c.ended, key)
	return ended
}

// Fill puts the Counter's counts of installation on r, its line, whether or not r's reading
// failed (Error), so every line carries them: each counter's own calls and content writes in its
// established window (Own, OwnWrites), the reset of that window where those counts are not empty,
// as GitHub's answers to the counted calls named it and never the reset a reading read (OwnReset),
// and the windows that ended since the installation's last line, which this line takes (Ended).
// It leaves GitHub's quota on r as it was. githubmeter fills every line it writes.
func (c *Counter) Fill(installation string, r *Reading) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.fill(window{installation: installation, counter: Core}, &r.Core, now)
	c.fill(window{installation: installation, counter: GraphQL}, &r.GraphQL, now)
}

// fill is Fill of one counter. The caller holds c.mu.
func (c *Counter) fill(key window, b *Bucket, now time.Time) {
	b.Ended = c.takeEnded(key, now)
	counts := ownCounts(c.live(key, now))
	b.Own, b.OwnWrites, b.OwnReset = counts.Own, counts.OwnWrites, counts.OwnReset
}

// Bucket is one counter of one installation as a reading reads it: GitHub's used count, limit and
// reset, and the program's own calls on it and the content writes among them by caller kind
// (Counter.Own, Counter.OwnWrites). Counter.Fill sets the rest, which a cipherd line alone logs:
// the reset of the window the own counts count in, and the windows that ended since the last line.
type Bucket struct {
	Used, Limit int
	Reset       time.Time
	Own         map[string]int
	OwnWrites   map[string]int
	OwnReset    time.Time
	Ended       []EndedWindow
}

// EndedWindow is one window of a counter whose reset passed: that reset, and the own calls and
// content writes the Counter counted in it by caller kind, as they stood when it ended.
type EndedWindow struct {
	Reset          time.Time
	Own, OwnWrites map[string]int
}

// CoreBucket is the REST core counter as the headers of a REST answer name it, the answer a
// reading takes it from: GET /repos/OWNER/REPO/actions/workflows?per_page=1. An answer whose
// X-RateLimit-Resource is not core, or that lacks the used count, the limit or the reset, is
// refused, so no reading carries a counter GitHub did not answer.
func CoreBucket(headers http.Header) (Bucket, error) {
	if resource := headers.Get(HeaderResource); resource != Core {
		return Bucket{}, fmt.Errorf("GitHub's answer names the %q counter, not core", resource)
	}
	used, err := strconv.Atoi(headers.Get(HeaderUsed))
	if err != nil || used < 0 {
		return Bucket{}, fmt.Errorf("GitHub's answer has no non-negative %s count: %q", HeaderUsed, headers.Get(HeaderUsed))
	}
	limit, err := strconv.Atoi(headers.Get(HeaderLimit))
	if err != nil || limit <= 0 {
		return Bucket{}, fmt.Errorf("GitHub's answer has no %s: %q", HeaderLimit, headers.Get(HeaderLimit))
	}
	reset, ok := epoch(headers.Get(HeaderReset))
	if !ok {
		return Bucket{}, fmt.Errorf("GitHub's answer has no %s epoch second: %q", HeaderReset, headers.Get(HeaderReset))
	}
	return Bucket{Used: used, Limit: limit, Reset: reset}, nil
}

// rateLimitCounter is one counter of GET /rate_limit's answer, as resources.<name> holds it.
type rateLimitCounter struct {
	Limit int   `json:"limit"`
	Used  *int  `json:"used"`
	Reset int64 `json:"reset"`
}

// bucket is the counter as a reading takes it, and an error naming resources.name where the answer
// holds no such counter, or one with no limit, no non-negative used count or no reset.
func (counter *rateLimitCounter) bucket(name string) (Bucket, error) {
	if counter == nil || counter.Limit <= 0 || counter.Used == nil || *counter.Used < 0 || counter.Reset <= 0 {
		return Bucket{}, fmt.Errorf("GitHub's rate_limit answer holds no resources.%s counter", name)
	}
	return Bucket{Used: *counter.Used, Limit: counter.Limit, Reset: time.Unix(counter.Reset, 0).UTC()}, nil
}

// GraphQLBucket is the GraphQL counter GET /rate_limit's answer, body, names as resources.graphql.
func GraphQLBucket(body []byte) (Bucket, error) {
	var answer struct {
		Resources struct {
			GraphQL *rateLimitCounter `json:"graphql"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Bucket{}, fmt.Errorf("GitHub's rate_limit answer is not JSON: %w", err)
	}
	return answer.Resources.GraphQL.bucket(GraphQL)
}

// RateLimitBuckets is the REST core and the GraphQL counters GET /rate_limit's answer, body, names
// as resources.core and resources.graphql, the one read of both, so that a reader of both names no
// field of GitHub's answer itself. An answer that lacks either is refused, as GraphQLBucket refuses
// one that lacks resources.graphql.
func RateLimitBuckets(body []byte) (core, graphql Bucket, err error) {
	var answer struct {
		Resources struct {
			Core    *rateLimitCounter `json:"core"`
			GraphQL *rateLimitCounter `json:"graphql"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Bucket{}, Bucket{}, fmt.Errorf("GitHub's rate_limit answer is not JSON: %w", err)
	}
	if core, err = answer.Resources.Core.bucket(Core); err != nil {
		return Bucket{}, Bucket{}, err
	}
	if graphql, err = answer.Resources.GraphQL.bucket(GraphQL); err != nil {
		return Bucket{}, Bucket{}, err
	}
	return core, graphql, nil
}

// Reading is one installation's reading, the line Write logs.
type Reading struct {
	Program, Process, Project string // "daemon", "dispatch" or "cipherd"; os.Hostname(); the daemon's project key, "" for Dispatch and cipherd
	// Incarnation, Seq and Final are a cipherd line's alone, and Incarnation is what makes a
	// reading one (Write): the 32 hex digits of the random id the process made when it started,
	// the line's place among that incarnation's lines for the installation, from 1, and whether it
	// is the process's stop line.
	Incarnation           string
	Seq                   int
	Final                 bool
	AppID, AppSlug        string
	Owner, InstallationID string
	Installations         int               // how many installations GET /app/installations listed for the App
	Permissions           map[string]string // the installation's permissions as GET /app/installations answered them to the App's JWT
	BeforeReset           bool              // the reading in the last minute before a reset
	Core, GraphQL         Bucket
	// Mints is the access-token requests the process sent for the installation since its last
	// line, which only a cipherd line carries, and only where it is not nil.
	Mints *int
	Error string // set on a failed reading, which then carries no quota of GitHub's
}

// Write logs r as one record at info, Msg its message.
//
// A daemon's or Dispatch's reading, one with no Incarnation, logs the program, the process, the
// project, the App's id and slug, the installation's owner and id, how many installations the
// App's list held, the installation's permissions as the list named them, whether it is the
// reading before a reset, and each counter's used count, limit, reset (RFC 3339), own counts and
// own content writes by caller kind. A failed reading carries its error instead of the counters,
// held to ErrorLimit bytes (errorText), so a pass still writes one line for each installation
// listed; it names the installation's permissions all the same, since the list named them
// whatever the reading did after it. A line that names no installation, a failed or empty list's,
// names no permissions; one that does names them as an object, {} where the list named none. It
// never names the rest of a cipherd line.
//
// A cipherd reading, one with an Incarnation, logs these fields and no others, in this order:
// program, process, incarnation, seq, final, project, app_id, app_slug, owner, installation_id,
// installations, permissions ({} where none) and before_reset; GitHub's quota, core_used,
// core_limit, core_reset, graphql_used, graphql_limit and graphql_reset, or where the reading
// failed, error in their place and none of them, never a zero; the own counts, core_own,
// core_own_writes, graphql_own and graphql_own_writes, every one of them on every line, a failed
// reading's too; core_own_reset and graphql_own_reset (RFC 3339), each where that counter's own
// counts are not empty; mints where it is not nil; and core_ended and graphql_ended, each where it
// holds a window, as a list of objects of reset (RFC 3339), own and own_writes, oldest first.
// Counter.Fill fills what the Counter holds of these.
func Write(log *slog.Logger, r Reading) {
	cipherd := r.Incarnation != ""
	attrs := make([]slog.Attr, 0, 32)
	attrs = append(attrs, slog.String("program", r.Program), slog.String("process", r.Process))
	if cipherd {
		attrs = append(attrs, slog.String("incarnation", r.Incarnation), slog.Int("seq", r.Seq), slog.Bool("final", r.Final))
	}
	attrs = append(attrs,
		slog.String("project", r.Project),
		slog.String("app_id", r.AppID),
		slog.String("app_slug", r.AppSlug),
		slog.String("owner", r.Owner),
		slog.String("installation_id", r.InstallationID),
		slog.Int("installations", r.Installations),
	)
	if cipherd || r.InstallationID != "" {
		attrs = append(attrs, slog.Any("permissions", orEmpty(r.Permissions)))
	}
	attrs = append(attrs, slog.Bool("before_reset", r.BeforeReset))
	switch {
	case r.Error != "":
		attrs = append(attrs, slog.String("error", errorText(r.Error)))
	case cipherd:
		attrs = appendQuota(attrs, Core, r.Core)
		attrs = appendQuota(attrs, GraphQL, r.GraphQL)
	default:
		attrs = appendOwn(appendQuota(attrs, Core, r.Core), Core, r.Core)
		attrs = appendOwn(appendQuota(attrs, GraphQL, r.GraphQL), GraphQL, r.GraphQL)
	}
	if cipherd {
		attrs = appendOwn(attrs, Core, r.Core)
		attrs = appendOwn(attrs, GraphQL, r.GraphQL)
		attrs = appendOwnReset(attrs, Core, r.Core)
		attrs = appendOwnReset(attrs, GraphQL, r.GraphQL)
		if r.Mints != nil {
			attrs = append(attrs, slog.Int("mints", *r.Mints))
		}
		attrs = appendEnded(attrs, Core, r.Core)
		attrs = appendEnded(attrs, GraphQL, r.GraphQL)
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

// orEmpty is m, or an empty map where m is nil, so a line writes {} rather than null.
func orEmpty[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

// appendQuota is attrs and GitHub's quota of counter, b: its used count, limit and reset.
func appendQuota(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	return append(attrs,
		slog.Int(counter+"_used", b.Used),
		slog.Int(counter+"_limit", b.Limit),
		slog.String(counter+"_reset", b.Reset.UTC().Format(time.RFC3339)),
	)
}

// appendOwn is attrs and the own calls and content writes of counter, b, each {} where none.
func appendOwn(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	return append(attrs, slog.Any(counter+"_own", orEmpty(b.Own)), slog.Any(counter+"_own_writes", orEmpty(b.OwnWrites)))
}

// appendOwnReset is attrs and the reset of the window counter's own counts, b's, count in, where
// they are not empty.
func appendOwnReset(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	if len(b.Own) == 0 {
		return attrs
	}
	return append(attrs, slog.String(counter+"_own_reset", b.OwnReset.UTC().Format(time.RFC3339)))
}

// endedLine is one ended window as a cipherd line writes it.
type endedLine struct {
	Reset     string         `json:"reset"`
	Own       map[string]int `json:"own"`
	OwnWrites map[string]int `json:"own_writes"`
}

// appendEnded is attrs and the ended windows of counter, b's, where it holds any, oldest first.
func appendEnded(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	if len(b.Ended) == 0 {
		return attrs
	}
	windows := make([]endedLine, 0, len(b.Ended))
	for _, ended := range b.Ended {
		windows = append(windows, endedLine{Reset: ended.Reset.UTC().Format(time.RFC3339), Own: orEmpty(ended.Own), OwnWrites: orEmpty(ended.OwnWrites)})
	}
	return append(attrs, slog.Any(counter+"_ended", windows))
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

// ContentWrite says whether a request to GitHub, method to path with body, is a content write,
// which a line counts in <counter>_own_writes: a REST POST, PATCH, PUT or DELETE, and a POST to
// GitHub's GraphQL endpoint (graphQLPaths) whose operation is a mutation, the one the JSON body's
// operationName names, else the document's only one. It reads at most the body's first
// GraphQLPeek bytes, and a body whose operation that read cannot name (cut there, no JSON object,
// a document it cannot read, an operationName no operation has, or several operations and no
// operationName) is a write, so a count of writes is never short. Every other method is no write.
// The Counter's Transport and the GitHub stand-in of the broker's tests both decide by it.
func ContentWrite(method, path string, body []byte) bool {
	switch method {
	case http.MethodPost:
		return !graphQLPaths[path] || graphQLMutation(body[:min(len(body), GraphQLPeek)])
	case http.MethodPatch, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// graphQLMutation says whether the operation a GraphQL request's body, head, runs is a mutation,
// and true where head names no operation (ContentWrite).
func graphQLMutation(head []byte) bool {
	var request struct {
		Query         string `json:"query"`
		OperationName string `json:"operationName"`
	}
	if json.Unmarshal(head, &request) != nil {
		return true
	}
	operations, read := graphQLOperations(request.Query)
	if !read {
		return true
	}
	if request.OperationName != "" {
		for _, operation := range operations {
			if operation.name == request.OperationName {
				return operation.kind == "mutation"
			}
		}
		return true
	}
	return len(operations) != 1 || operations[0].kind == "mutation"
}

// graphQLOperation is one operation a GraphQL document defines: query, mutation or subscription,
// and its name, "" for an anonymous one.
type graphQLOperation struct {
	kind, name string
}

// graphQLOperations reads the operations a GraphQL document defines, in order, skipping its
// fragments, strings, comments, variables, directives and every selection set, and false for a
// document it cannot read: a string left open, a bracket left open or closed twice, or a word at
// the top of the document that begins no definition.
func graphQLOperations(document string) ([]graphQLOperation, bool) {
	var operations []graphQLOperation
	depth := 0
	// defining is whether a definition has begun at the top whose selection set has not closed;
	// naming, whether the next word at the top is its operation's name.
	defining, naming := false, false
	for i := 0; i < len(document); {
		c := document[i]
		switch {
		case c == '#':
			end := strings.IndexByte(document[i:], '\n')
			if end < 0 {
				return operations, depth == 0 && !defining
			}
			i += end + 1
		case strings.HasPrefix(document[i:], `"""`):
			end := i + 3
			for !strings.HasPrefix(document[end:], `"""`) {
				if end >= len(document) {
					return nil, false
				}
				if strings.HasPrefix(document[end:], `\"""`) {
					end += 4
					continue
				}
				end++
			}
			i = end + 3
		case c == '"':
			end := i + 1
			for end < len(document) && document[end] != '"' {
				if document[end] == '\n' {
					return nil, false
				}
				if document[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(document) {
				return nil, false
			}
			i = end + 1
		case c == '{' || c == '(' || c == '[':
			if depth == 0 && c == '{' && !defining {
				// The shorthand: a selection set alone is an anonymous query.
				operations = append(operations, graphQLOperation{kind: "query"})
			}
			if depth == 0 {
				defining = true
			}
			naming = false
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			depth--
			if depth < 0 {
				return nil, false
			}
			if depth == 0 && c == '}' {
				defining = false
			}
			i++
		case c == '@':
			// A directive's name is no operation's.
			naming = false
			i++
			for i < len(document) && graphQLNameByte(document[i]) {
				i++
			}
		case graphQLNameByte(c):
			end := i
			for end < len(document) && graphQLNameByte(document[end]) {
				end++
			}
			word := document[i:end]
			i = end
			if depth > 0 {
				continue
			}
			switch {
			case naming:
				operations[len(operations)-1].name = word
				naming = false
			case defining:
			case word == "query" || word == "mutation" || word == "subscription":
				operations = append(operations, graphQLOperation{kind: word})
				defining, naming = true, true
			case word == "fragment":
				defining = true
			default:
				return nil, false
			}
		default:
			i++
		}
	}
	return operations, depth == 0 && !defining
}

// graphQLNameByte reports whether c may be part of a GraphQL name (or of a number, which the
// reader skips with the names inside a selection set).
func graphQLNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

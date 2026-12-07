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
// none. cipherd's line has a shape of its own (CipherdReading, WriteCipherd): its incarnation, its
// seq and whether it is the stop line, the reset of the window its own counts count in, its token
// requests (mints) and the ended windows it takes, and a failed reading's line carries all of
// those beside its error, in place of GitHub's quota alone. The daemon's and Dispatch's lines
// (Write) keep their form, with the two write fields added.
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
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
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
	// ended since Fill last took them, oldest first, which only such a Counter keeps.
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

// ownCounts is a live window's calls and the content writes among them, by caller kind, for
// OwnCounts and Fill: copies the caller owns, and empty, never nil, for nil, a counter with no live
// window. The caller holds c.mu.
func ownCounts(counts *counted) Bucket {
	if counts == nil {
		return Bucket{Own: map[string]int{}, OwnWrites: map[string]int{}}
	}
	b := Bucket{Own: maps.Clone(counts.byKind), OwnWrites: maps.Clone(counts.writes)}
	if len(b.Own) > 0 {
		b.OwnReset = counts.reset
	}
	return b
}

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

// Bucket is one counter of one installation as a reading reads it: GitHub's used count, limit and
// reset, and the program's own calls on it and the content writes among them by caller kind
// (Counter.OwnCounts). Counter.Fill sets the rest, which cipherd's line alone logs
// (WriteCipherd): the reset of the window the own counts count in, and the windows that ended
// since the last line.
type Bucket struct {
	Used, Limit int
	Reset       time.Time
	Own         map[string]int
	OwnWrites   map[string]int
	OwnReset    time.Time
	Ended       []EndedWindow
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

// Package githubrate is the GitHub rate reading the Legion daemon and Dispatch both log: one JSON
// line, github_rate_reading, for each installation of a GitHub App, with the used count, the limit
// and the reset of the installation's REST core counter and its GraphQL counter, and the count of
// the program's own calls on each counter since that counter's last reset, by caller kind.
//
// GitHub budgets each installation, not each program, and gives no breakdown by caller. Its used
// counts are REST requests or GraphQL points; the own counts are answered calls (Counter), a 304
// Not Modified, which GitHub does not charge, aside. A GraphQL call can cost several points, and a
// refused REST call can cost nothing, so subtracting the own counts does not measure the use of
// every other holder.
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
// by installation, counter and caller kind, since each counter's last reset as GitHub's answers
// name it, and notes the secondary limits GitHub answers those tokens with (SecondaryUntil). It
// keeps the SHA-256 of each token it is given, never the token. It is the program's own: a
// secondary limit another program, or another process of the same program, met is not in it.
type Counter struct {
	mu        sync.Mutex
	now       func() time.Time
	tokens    map[[sha256.Size]byte]registration
	counts    map[window]*counted
	secondary map[string]time.Time
	receipts  *ReceiptStream
	observer  func(Answered)
}

// registration names a token's installation or marks an App JWT, and records when it was registered.
type registration struct {
	installation string
	at           time.Time
	appName      string

	// app marks an App JWT: native receipts identify it, but legacy own-call counts exclude it.
	app bool
}

// window is one counter of one installation.
type window struct {
	installation, counter string
}

// counted is one window's first reset, bounded expiry, calls and largest observed used count.
type counted struct {
	first, reset time.Time
	used, limit  int
	byKind       map[string]int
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
		secondary: map[string]time.Time{},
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

// RegisterInstallation associates an installation token with its App role.
func (c *Counter) RegisterInstallation(token, installation, app string) {
	if c == nil || token == "" || installation == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.register(hash, registration{installation: installation, appName: app, at: c.now()})
}

// RegisterAppIdentity associates an App JWT with its App role.
func (c *Counter) RegisterAppIdentity(token, app string) {
	if c == nil || token == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.register(hash, registration{app: true, appName: app, at: c.now()})
}

// Answered describes one transport attempt, including an attempt with no response.
type Answered struct {
	Installation, App, Caller, Bucket string
	Status int
	ContentWrite bool
}

// SetObserver sets the optional attempt observer.
func (c *Counter) SetObserver(fn func(Answered)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observer = fn
}

// ContentWrite reports whether the request attempts to write GitHub content.
func ContentWrite(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	path := r.URL.Path
	if r.Method == http.MethodPost && strings.HasSuffix(path, "/access_tokens") {
		prefix := strings.TrimSuffix(path, "/access_tokens")
		index := strings.LastIndex(prefix, "/app/installations/")
		if index >= 0 && !strings.Contains(prefix[index+len("/app/installations/"):], "/") {
			return false
		}
	}
	if strings.HasSuffix(path, "/graphql") {
		var body io.ReadCloser
		if r.GetBody != nil {
			var err error
			body, err = r.GetBody()
			if err != nil {
				return false
			}
			defer body.Close()
		} else {
			if r.Body == nil {
				return false
			}
			original := r.Body
			data, err := io.ReadAll(original)
			var replay io.Reader = bytes.NewReader(data)
			if err != nil {
				replay = io.MultiReader(replay, &replayError{err: err}, original)
			}
			r.Body = replayBody{Reader: replay, Closer: original}
			if err != nil {
				return false
			}
			body = io.NopCloser(bytes.NewReader(data))
		}
		var document struct {
			Query string `json:"query"`
			OperationName string `json:"operationName"`
		}
		if json.NewDecoder(body).Decode(&document) != nil {
			return false
		}
		return graphQLMutation(document.Query, document.OperationName)
	}
	return true
}

func isGraphQLNameByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

type replayBody struct {
	io.Reader
	io.Closer
}

type replayError struct { err error }

func (r *replayError) Read([]byte) (int, error) {
	err := r.err
	r.err = io.EOF
	return 0, err
}

// graphQLMutation selects the operation GitHub will execute. The lexer ignores
// comments and strings, so words and braces inside them are not definitions.
func graphQLMutation(document, selected string) bool {
	lexer := graphQLLexer{text: document}
	var count, matches int
	var soleMutation, selectedMutation bool
	for {
		token := lexer.next()
		if token == "" {
			break
		}
		kind, name := token, ""
		shorthand := token == "{"
		if !shorthand && kind != "query" && kind != "mutation" && kind != "subscription" && kind != "fragment" {
			return false
		}
		if !shorthand {
			next := lexer.next()
			if next == "" {
				return false
			}
			if isGraphQLNameByte(next[0]) {
				name = next
				next = lexer.next()
			}
			parens, brackets := 0, 0
			for next != "" {
				if next == "{" && parens == 0 && brackets == 0 {
					break
				}
				switch next {
				case "(":
					parens++
				case ")":
					parens--
				case "[":
					brackets++
				case "]":
					brackets--
				}
				if parens < 0 || brackets < 0 {
					return false
				}
				next = lexer.next()
			}
			if next != "{" {
				return false
			}
		}
		depth := 1
		for depth > 0 {
			next := lexer.next()
			if next == "" {
				return false
			}
			switch next {
			case "{":
				depth++
			case "}":
				depth--
			}
		}
		if kind == "fragment" {
			continue
		}
		count++
		soleMutation = kind == "mutation"
		if selected != "" && name == selected {
			matches++
			selectedMutation = kind == "mutation"
		}
	}
	if selected != "" {
		return matches == 1 && selectedMutation
	}
	return count == 1 && soleMutation
}

type graphQLLexer struct { text string; pos int }

func (l *graphQLLexer) next() string {
	for l.pos < len(l.text) {
		c := l.text[l.pos]
		if c == '#' {
			for l.pos < len(l.text) && l.text[l.pos] != '\n' && l.text[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',' {
			l.pos++
			continue
		}
		if c == '"' {
			block := strings.HasPrefix(l.text[l.pos:], `"""`)
			l.pos++
			if block { l.pos += 2 }
			for l.pos < len(l.text) {
				if l.text[l.pos] == '\\' {
					l.pos += 2
					continue
				}
				if block && strings.HasPrefix(l.text[l.pos:], `"""`) {
					l.pos += 3
					return "\"\""
				}
				if !block && l.text[l.pos] == '"' {
					l.pos++
					return "\"\""
				}
				l.pos++
			}
			return ""
		}
		start := l.pos
		l.pos++
		if isGraphQLNameByte(c) {
			for l.pos < len(l.text) && isGraphQLNameByte(l.text[l.pos]) {
				l.pos++
			}
		}
		return l.text[start:l.pos]
	}
	return ""
}

func (c *Counter) answered(request *http.Request, response *http.Response, contentWrite bool) {
	answer := Answered{Installation: "none", App: "other", Caller: CallerOf(request.Context()), Bucket: "other", ContentWrite: contentWrite}
	if response != nil {
		answer.Status = response.StatusCode
		resource := response.Header.Get("X-RateLimit-Resource")
		switch resource {
		case Core, GraphQL:
			answer.Bucket = resource
		case "":
			if strings.HasSuffix(request.URL.Path, "/graphql") {
				answer.Bucket = GraphQL
			} else {
				answer.Bucket = Core
			}
		}
	}
	c.mu.Lock()
	if token, ok := bearer(request.Header.Get("Authorization")); ok {
		held, registered := c.tokens[sha256.Sum256([]byte(token))]
		if registered && c.now().Sub(held.at) <= tokenLife {
			if held.installation != "" {
				answer.Installation = held.installation
			}
			if held.appName != "" {
				answer.App = held.appName
			}
		}
	}
	observer := c.observer
	c.mu.Unlock()
	if observer != nil {
		observer(answer)
	}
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

// Transport is base, or http.DefaultTransport when base is nil, counting each answer to a request
// whose Authorization header carries a registered token, under the counter the answer's
// X-RateLimit-Resource names, core or graphql and no other, and the caller kind of the request's
// context (CallerOf). A different reset starts a new window only after the held window expires;
// conflicting non-idle answers are ignored. Idle answers count in a live window but move none.
// A request with no registered installation token is never included in legacy counts, including
// a registered App JWT; neither is GitHub's GET /rate_limit endpoint (rateLimitPaths), which costs
// nothing, nor an answer of 304 Not Modified, which GitHub charges an authenticated request nothing
// for. It also notes each secondary limit GitHub answers a registered installation token with
// (SecondaryUntil). When a receipt stream is installed, every attempt is recorded separately.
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
	attempt, startErr := t.counter.beginNative(request)
	if startErr != nil {
		return nil, startErr
	}
	t.counter.mu.Lock()
	observing := t.counter.observer != nil
	t.counter.mu.Unlock()
	contentWrite := observing && ContentWrite(request)
	response, err := t.base.RoundTrip(request)
	attempt.answered(request, response, err)
	if err != nil {
		if observing {
			t.counter.answered(request, response, contentWrite)
		}
		return response, err
	}
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
		t.counter.noteSecondary(request, response)
	}
	if response.StatusCode != http.StatusNotModified && !rateLimitPaths[request.URL.Path] {
		t.counter.count(request, response.Header)
	}
	if observing {
		t.counter.answered(request, response, contentWrite)
	}
	return response, nil
}

// longestSecondaryWait bounds the wait a secondary limit is noted for. GitHub counts its limits
// within the hour, so an answer asking for longer is read as an hour, never as no wait.
const longestSecondaryWait = time.Hour

// limitPeek is how much of a refusal's body is read for GitHub's wording of a rate limit: its
// refusal is a short JSON message, and the rest of the body is the caller's whether or not it was
// read.
const limitPeek = 64 << 10

// secondaryWording is what GitHub's secondary limit says in its refusal's message: "You have
// exceeded a secondary rate limit", and the older wording of the same limit, "You have triggered
// an abuse detection mechanism". GitHub writes those sentences for nothing else.
var secondaryWording = []string{"secondary rate limit", "abuse detection mechanism"}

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
	if !registered || held.app || at.Sub(held.at) > tokenLife {
		return
	}
	message := strings.ToLower(peekBody(response))
	named := false
	for _, wording := range secondaryWording {
		named = named || strings.Contains(message, wording)
	}
	retryAfter := response.Header.Get("Retry-After")
	switch {
	case named:
	case response.Header.Get("X-RateLimit-Remaining") == "0":
		return
	case retryAfter == "" && response.StatusCode == http.StatusForbidden && !strings.Contains(message, "rate limit"):
		return
	}
	until := at.Add(secondaryWait(retryAfter, at))
	c.mu.Lock()
	defer c.mu.Unlock()
	if until.After(c.secondary[held.installation]) {
		c.secondary[held.installation] = until
	}
}

// peekBody is the head of response's body, at most limitPeek bytes, put back in front of the rest
// so the caller reads the body whole. A body that cannot be read is "".
func peekBody(response *http.Response) string {
	if response.Body == nil {
		return ""
	}
	head, err := io.ReadAll(io.LimitReader(response.Body, limitPeek))
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), response.Body), response.Body}
	if err != nil {
		return ""
	}
	return string(head)
}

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

// count counts one answer, headers, to request (Transport).
func (c *Counter) count(request *http.Request, headers http.Header) {
	token, ok := bearer(request.Header.Get("Authorization"))
	if !ok {
		return
	}
	resource := headers.Get("X-RateLimit-Resource")
	if resource != Core && resource != GraphQL {
		return
	}
	// Zero when the answer names no reset, which starts no window and keeps the one held.
	reset, _ := epoch(headers.Get("X-RateLimit-Reset"))
	used, err := strconv.Atoi(headers.Get("X-RateLimit-Used"))
	if err != nil {
		used = -1 // An absent used header does not identify GitHub's explicit idle answer.
	}
	limit, _ := strconv.Atoi(headers.Get("X-RateLimit-Limit"))
	kind := CallerOf(request.Context())
	// Hashed before the lock, so a count holds it for the map reads alone.
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.tokens[hash]
	now := c.now()
	if !ok || held.app || now.Sub(held.at) > tokenLife {
		return
	}
	counts, accepted := c.observe(held.installation, resource, Bucket{Used: used, Limit: limit, Reset: reset}, now)
	if !accepted || counts == nil {
		return
	}
	counts.byKind[kind]++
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
	return c.own(installation, Core), c.own(installation, GraphQL)
}

func (c *Counter) own(installation, counter string) map[string]int {
	counts := c.counts[window{installation: installation, counter: counter}]
	if counts == nil || (!counts.reset.IsZero() && !c.now().Before(counts.reset)) {
		return map[string]int{}
	}
	return maps.Clone(counts.byKind)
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
	Error                     string // set on a failed reading, which then carries no Bucket
}

// Write logs r as one record at info, Msg its message: the program, the process, the project, the
// App's id and slug, the installation's owner and id, how many installations the App's list held,
// the installation's permissions as the list named them, whether it is the reading before a reset,
// and each counter's used count, limit, reset (RFC 3339) and own counts by caller kind. A failed
// reading carries its error instead of the counters, held to ErrorLimit bytes (errorText), so a
// pass still writes one line for each installation listed; it names the installation's
// permissions all the same, since the list named them whatever the reading did after it. A line
// that names no installation, a failed or empty list's, names no permissions; one that does names
// them as an object, {} where the list named none.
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
		attrs = append(attrs, bucketAttrs(GraphQL, r.GraphQL)...)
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

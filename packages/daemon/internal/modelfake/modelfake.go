// Package modelfake is the daemon module's stand-in for the model providers, and its one writer of
// their wire formats. One httptest server serves three APIs under one URL, each held to answers the
// model gateway gave (testdata/captured, and the contract tests in modelfake_test.go):
//
//   - POST …/anthropic/v1/messages: Anthropic Messages, streamed or whole;
//   - POST …/openai/v1/responses: OpenAI Responses, streamed;
//   - POST …/gateway/v1/chat/completions: Chat Completions, streamed.
//
// A base URL may start with /tag/<label>/, which the stand-in strips and records, so the requests
// of several callers that share one stand-in are told apart.
//
// A request is answered by the first rule a test scripted that matches it (Rule). A request no rule
// matches is answered with the API's error object, status 500, and kept in Unanswered; the test
// then fails, naming it, so a request nobody planned never passes as an answer.
package modelfake

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// API is one of the three provider APIs the stand-in serves, named by the path segment its base
// URL ends in.
type API string

const (
	// Anthropic is Anthropic's Messages API, under …/anthropic/v1/messages.
	Anthropic API = "anthropic"
	// Responses is OpenAI's Responses API, under …/openai/v1/responses.
	Responses API = "openai"
	// Chat is the Chat Completions API a gateway serves, under …/gateway/v1/chat/completions.
	Chat API = "gateway"
)

// Options are a stand-in's settings.
type Options struct {
	// Keys are the one key each API takes. A request of an API with a key that carries any other
	// key is answered 401 with the gateway's refusal. An API with no key takes any.
	Keys map[API]string
	// CacheTTL is the prompt-cache window: 5 minutes when zero, no cache when negative.
	CacheTTL time.Duration
}

// Rule is one answer a test plans: which requests it answers and the turn it answers them with.
// Every field that is set must match.
type Rule struct {
	// API is the API the request is of; any API when empty.
	API API
	// Label matches the tag of the request's base URL when set.
	Label string
	// Model matches the request's model when set.
	Model string
	// Contains are texts each of which must be in the request's text: its system prompt or
	// instructions, its messages and its tool results.
	Contains []string
	// Match matches more where Contains cannot say it.
	Match func(Request) bool
	// Once has the rule answer the first request it matches and no other.
	Once bool
	// Turn is the answer.
	Turn Turn
}

// Turn is one answer of a model: what it says, the calls it makes, and how its stream ends.
type Turn struct {
	// Text is the turn's prose.
	Text string
	// Calls are the tool calls the turn makes, in order.
	Calls []Call
	// Thinking is Anthropic's signed thinking before the turn's other blocks; on Chat, its text is
	// the reasoning_content a gateway streams and its signature a Gemini thought signature.
	Thinking *Thinking
	// Reasoning are OpenAI Responses reasoning items, in order, each before the call it is
	// followed by (Reasoning.Follow).
	Reasoning []Reasoning
	// Search is Anthropic's server web search, made before the turn's text.
	Search *Search
	// Stop is the API's own stop: Anthropic's stop_reason, Responses' "incomplete" or "failed"
	// (completed when empty), Chat's finish_reason. Empty picks the stop the turn's content takes:
	// a tool-use stop where it calls a tool, the length stop where it is cut (CutAt), else the
	// end of a turn.
	Stop string
	// CutAt cuts the last call's input, or the text of a turn with no call, after this many
	// bytes: the turn an output bound ends.
	CutAt int
	// Status answers the API's error object with this status in place of a turn, and ErrorBody,
	// when set, in place of that object.
	Status    int
	ErrorBody string
	// Delay is how long the turn waits before it is answered; a streamed turn waits after its
	// opening events, as a provider that has begun and then stalls.
	Delay time.Duration
	// Hold has the turn wait, as Delay does, until Release(Hold), or until the caller gives up.
	Hold string
	// Usage is what the turn reports. Input and output tokens the stand-in counts where they are
	// zero, and cache tokens it takes from its cache unless CacheRead or CacheWrite is set.
	Usage Usage
}

// Call is one tool call: the provider's id for it, the tool, and its input as JSON text.
type Call struct {
	ID, Name, Input string
}

// Thinking is a block of thinking and the signature that must be replayed with it.
type Thinking struct {
	Text, Signature string
}

// Reasoning is one OpenAI Responses reasoning item: its id, its summary, its encrypted content,
// and the kind of item the next of the turn's calls is written as after it, "computer_call" or
// "function_call" (none when empty).
type Reasoning struct {
	ID, Summary, EncryptedContent, Follow string
}

// Search is one Anthropic server web search: its query, its results, and the text of the first
// result the turn cites.
type Search struct {
	Query   string
	Results []SearchResult
	Cited   string
}

// SearchResult is one result of a web search: its page, its title and its age, null when empty.
type SearchResult struct {
	URL, Title, PageAge string
}

// Usage is a turn's tokens.
type Usage struct {
	Input, Output, CacheRead, CacheWrite int
}

// Request is one model request the stand-in got.
type Request struct {
	// Label is the tag of the base URL the request came through, empty without one.
	Label string
	// API, Path and Model are the request's API, its path without the tag, and the model it asks.
	API         API
	Path, Model string
	// Header is the request's headers, each credential redacted.
	Header http.Header
	// Body is the request's body, and Text its text (Rule.Contains).
	Body []byte
	Text string
	// Tools are the names of the tools the request offers, in its order.
	Tools []string
	// Time is when the request arrived.
	Time time.Time
	// Rule is the index, among every rule scripted, of the rule that answered, -1 for none.
	Rule int
}

// Fake is one stand-in for the model providers.
type Fake struct {
	t      testing.TB
	server *httptest.Server
	keys   map[API]string

	mu       sync.Mutex
	rules    []*scripted
	requests []Request
	missed   []int // indexes into requests of those no rule answered
	cache    []cacheEntry
	ttl      time.Duration
	holds    map[string]*hold
}

// scripted is one rule and whether a Once rule is used up.
type scripted struct {
	Rule
	used bool
}

// hold is one name turns wait on: closed once released, and how many requests wait on it now.
type hold struct {
	released chan struct{}
	waiting  int
}

// defaultCacheTTL is the prompt-cache window when Options.CacheTTL is zero.
const defaultCacheTTL = 5 * time.Minute

// Start starts a stand-in. When the test ends it fails the test naming each request no rule
// answered, then closes.
func Start(t testing.TB, o Options) *Fake {
	t.Helper()
	f := &Fake{t: t, keys: o.Keys, holds: map[string]*hold{}}
	f.SetCacheTTL(o.CacheTTL)
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	t.Cleanup(func() {
		for _, r := range f.Unanswered() {
			t.Errorf("modelfake: no rule answered %s %s (label %q, model %q), whose text ends: %s", r.API, r.Path, r.Label, r.Model, tail(r.Text, 400))
		}
	})
	return f
}

func tail(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return "…" + text[len(text)-n:]
}

// URL is the stand-in's root URL.
func (f *Fake) URL() string { return f.server.URL }

// BaseURL is the base URL a client of api is given, under the tag label when it is not empty:
// …/anthropic for Anthropic, whose client adds /v1/messages, and …/openai/v1 and …/gateway/v1 for
// the two OpenAI APIs, whose clients add /responses and /chat/completions.
func (f *Fake) BaseURL(api API, label string) string {
	base := f.server.URL
	if label != "" {
		base += "/tag/" + label
	}
	base += "/" + string(api)
	if api != Anthropic {
		base += "/v1"
	}
	return base
}

// Script adds rules after those already scripted.
func (f *Fake) Script(rules ...Rule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rule := range rules {
		f.rules = append(f.rules, &scripted{Rule: rule})
	}
}

// SetCacheTTL changes the prompt-cache window (Options.CacheTTL): 5 minutes when zero, no cache
// when negative.
func (f *Fake) SetCacheTTL(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d == 0 {
		d = defaultCacheTTL
	}
	f.ttl = d
}

// Requests are the model requests the stand-in got, in order, a request refused for its key or for
// a forced tool choice among them (Rule -1).
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Unanswered are the requests no rule answered, on a route of the stand-in's or not; a request
// refused for its key or for a forced tool choice is not among them.
func (f *Fake) Unanswered() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	missed := make([]Request, len(f.missed))
	for i, index := range f.missed {
		missed[i] = f.requests[index]
	}
	return missed
}

// Release lets every turn that waits on name, and every later one, go on.
func (f *Fake) Release(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hold(name)
	select {
	case <-h.released:
	default:
		close(h.released)
	}
}

// Held is how many requests wait on name now.
func (f *Fake) Held(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hold(name).waiting
}

// hold is name's hold, made on first use. The caller holds f.mu.
func (f *Fake) hold(name string) *hold {
	h, ok := f.holds[name]
	if !ok {
		h = &hold{released: make(chan struct{})}
		f.holds[name] = h
	}
	return h
}

// route is what a request's path names: its tag's label, the path without the tag, the API, and
// whether it is a model call, a token count or a model listing.
type route struct {
	label, path string
	api         API
	kind        string
}

// The kinds of route the stand-in serves; every other request is no route of its.
const (
	routeCall   = "call"
	routeCount  = "count_tokens"
	routeModels = "models"
)

func routeOf(r *http.Request) route {
	path := r.URL.Path
	var ro route
	if rest, ok := strings.CutPrefix(path, "/tag/"); ok {
		label, after, _ := strings.Cut(rest, "/")
		ro.label, path = label, "/"+after
	}
	ro.path = path
	segment, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	ro.api = API(segment)
	switch {
	case r.Method == http.MethodGet && slices.Contains([]API{Anthropic, Responses, Chat}, ro.api) && path == "/"+segment+"/v1/models":
		ro.kind = routeModels
	case r.Method != http.MethodPost:
	case path == "/anthropic/v1/messages", path == "/openai/v1/responses", path == "/gateway/v1/chat/completions":
		ro.kind = routeCall
	case path == "/anthropic/v1/messages/count_tokens":
		ro.kind = routeCount
	}
	return ro
}

// redacted is a request's headers with each credential's value replaced.
func redacted(header http.Header) http.Header {
	clone := header.Clone()
	for _, name := range []string{"Authorization", "X-Api-Key", "Api-Key", "Cookie"} {
		if clone.Get(name) != "" {
			clone.Set(name, "REDACTED")
		}
	}
	return clone
}

// credential is the key a request carries: X-Api-Key on Anthropic, or the bearer of its
// Authorization.
func credential(api API, header http.Header) string {
	if key := header.Get("X-Api-Key"); api == Anthropic && key != "" {
		return key
	}
	return strings.TrimPrefix(header.Get("Authorization"), "Bearer ")
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	ro := routeOf(r)
	// The gateway checks the credential before it reads anything of the request
	// (testdata/captured/README.md), so a key the API does not take is refused on every route.
	refused := func() bool {
		key := f.keys[ro.api]
		return key != "" && credential(ro.api, r.Header) != key
	}
	switch ro.kind {
	case routeModels, routeCount:
		if refused() {
			writeJSON(w, http.StatusUnauthorized, refusedKey)
			return
		}
	}
	switch ro.kind {
	case routeModels:
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	case routeCount:
		p, _ := parse(Anthropic, body)
		writeJSON(w, http.StatusOK, map[string]any{"input_tokens": tokens(string(p.prompt))})
		return
	}
	p, ok := parse(ro.api, body)
	request := Request{
		Label: ro.label, API: ro.api, Path: ro.path, Model: p.model, Header: redacted(r.Header),
		Body: body, Text: p.text, Tools: p.tools, Time: time.Now(), Rule: -1,
	}
	api := ro.api
	if api != Anthropic && api != Responses {
		api = Chat
	}
	f.mu.Lock()
	index := len(f.requests)
	f.requests = append(f.requests, request)
	miss := func(status int, message string) {
		f.missed = append(f.missed, index)
		f.mu.Unlock()
		WriteError(w, api, status, message)
	}
	if refused() {
		f.mu.Unlock()
		writeJSON(w, http.StatusUnauthorized, refusedKey)
		return
	}
	switch {
	case ro.kind != routeCall:
		miss(http.StatusNotFound, fmt.Sprintf("modelfake: no route %s %s", r.Method, ro.path))
		return
	case !ok:
		miss(http.StatusBadRequest, "modelfake: the request's body is no JSON object")
		return
	}
	if ro.api == Anthropic && p.forcedChoice && refusesForcedChoice(p.model) {
		f.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, refusedForcedChoice(p.model))
		return
	}
	if !p.stream && ro.api != Anthropic {
		miss(http.StatusBadRequest, "modelfake: this API is served streamed only")
		return
	}
	rule := -1
	for i, s := range f.rules {
		if !s.used && s.matches(request) {
			rule = i
			s.used = s.Once
			break
		}
	}
	if rule < 0 {
		miss(http.StatusInternalServerError, "modelfake: no rule answers this request")
		return
	}
	f.requests[index].Rule = rule
	turn := f.rules[rule].Turn
	key := string(ro.api) + "\x00" + p.model + "\x00" + credential(ro.api, r.Header)
	now := time.Now()
	usage := cached(f.cache, ro.api, key, p, f.ttl, now)
	if f.ttl > 0 {
		f.cache = append(f.cache, cacheEntry{key: key, prompt: p.prompt, marks: p.marks, at: now})
	}
	f.mu.Unlock()
	if turn.Usage.Input > 0 {
		usage.Input = turn.Usage.Input
	}
	if turn.Usage.CacheRead > 0 || turn.Usage.CacheWrite > 0 {
		usage.CacheRead, usage.CacheWrite = turn.Usage.CacheRead, turn.Usage.CacheWrite
	}
	f.answer(w, r.Context(), ro.api, p, usage, turn)
}

// matches is whether the rule answers request.
func (s *scripted) matches(request Request) bool {
	switch {
	case s.API != "" && s.API != request.API,
		s.Label != "" && s.Label != request.Label,
		s.Model != "" && s.Model != request.Model:
		return false
	}
	for _, text := range s.Contains {
		if !strings.Contains(request.Text, text) {
			return false
		}
	}
	return s.Match == nil || s.Match(request)
}

// answer writes turn: its error object, the whole message of an Anthropic request that asked for
// no stream, or its stream, whose opening goes out before the turn waits (Delay, Hold).
func (f *Fake) answer(w http.ResponseWriter, ctx context.Context, api API, p parsed, usage Usage, turn Turn) {
	if turn.Status != 0 {
		if !f.wait(ctx, turn) {
			return
		}
		if turn.ErrorBody != "" {
			w.Header().Set("Content-Type", jsonType)
			w.WriteHeader(turn.Status)
			_, _ = io.WriteString(w, turn.ErrorBody)
			return
		}
		WriteError(w, api, turn.Status, fmt.Sprintf("modelfake: the turn answers %d", turn.Status))
		return
	}
	if !p.stream {
		if f.wait(ctx, turn) {
			writeWhole(w, p.model, usage, turn)
		}
		return
	}
	s := open(w, api, p.model, usage, p.echo)
	if f.wait(ctx, turn) {
		s.Finish(turn)
	}
}

// wait waits out turn's Delay, then its Hold until it is released, and answers false where the
// caller gave up first.
func (f *Fake) wait(ctx context.Context, turn Turn) bool {
	if turn.Delay > 0 {
		timer := time.NewTimer(turn.Delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return false
		}
	}
	if turn.Hold == "" {
		return true
	}
	f.mu.Lock()
	h := f.hold(turn.Hold)
	h.waiting++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		h.waiting--
		f.mu.Unlock()
	}()
	select {
	case <-h.released:
		return true
	case <-ctx.Done():
		return false
	}
}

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

type API string

const (
	Anthropic API = "anthropic"
	Responses API = "openai"
	Chat      API = "gateway"
)

type Options struct {
	Keys     map[API]string
	CacheTTL time.Duration
}

type Rule struct {
	API      API
	Label    string
	Model    string
	Contains []string
	Match    func(Request) bool
	Once     bool
	Turn     Turn
}

type Turn struct {
	Text      string
	Calls     []Call
	Thinking  *Thinking
	Reasoning []Reasoning
	Search    *Search
	Stop      string
	CutAt     int
	Status    int
	ErrorBody string
	Delay     time.Duration
	Hold      string
	Usage     Usage
}

type Call struct {
	ID, Name, Input string
}

type Thinking struct {
	Text, Signature string
}

type Reasoning struct {
	ID, Summary, EncryptedContent, Follow string
}

type Search struct {
	Query   string
	Results []SearchResult
	Cited   string
}

type SearchResult struct {
	URL, Title, PageAge string
}

type Usage struct {
	Input, Output, CacheRead, CacheWrite int
}

type Request struct {
	Label       string
	API         API
	Path, Model string
	Header      http.Header
	Body        []byte
	Text        string
	Tools       []string
	Time        time.Time
	Rule        int
}

type Fake struct {
	t      testing.TB
	server *httptest.Server
	keys   map[API]string

	mu       sync.Mutex
	rules    []*scripted
	requests []Request
	missed   []int
	cache    []cacheEntry
	ttl      time.Duration
	holds    map[string]*hold
}

type scripted struct {
	Rule
	used bool
}

type hold struct {
	released chan struct{}
	waiting  int
}

const defaultCacheTTL = 5 * time.Minute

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

func (f *Fake) URL() string { return f.server.URL }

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

func (f *Fake) Script(rules ...Rule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rule := range rules {
		f.rules = append(f.rules, &scripted{Rule: rule})
	}
}

func (f *Fake) SetCacheTTL(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d == 0 {
		d = defaultCacheTTL
	}
	f.ttl = d
}

func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *Fake) Unanswered() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	missed := make([]Request, len(f.missed))
	for i, index := range f.missed {
		missed[i] = f.requests[index]
	}
	return missed
}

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

func (f *Fake) Held(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hold(name).waiting
}

func (f *Fake) hold(name string) *hold {
	h, ok := f.holds[name]
	if !ok {
		h = &hold{released: make(chan struct{})}
		f.holds[name] = h
	}
	return h
}

type route struct {
	label, path string
	api         API
	kind        string
}

const (
	routeCall      = "call"
	routeCount     = "count_tokens"
	routeModels    = "models"
	routeOtherRead = "other read"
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
	case r.Method == http.MethodGet:
		ro.kind = routeOtherRead
	case r.Method != http.MethodPost:
	case path == "/anthropic/v1/messages", path == "/openai/v1/responses", path == "/gateway/v1/chat/completions":
		ro.kind = routeCall
	case path == "/anthropic/v1/messages/count_tokens":
		ro.kind = routeCount
	}
	return ro
}

func redacted(header http.Header) http.Header {
	clone := header.Clone()
	for _, name := range []string{"Authorization", "X-Api-Key", "Api-Key", "Cookie"} {
		if clone.Get(name) != "" {
			clone.Set(name, "REDACTED")
		}
	}
	return clone
}

func credential(api API, header http.Header) string {
	if key := header.Get("X-Api-Key"); api == Anthropic && key != "" {
		return key
	}
	return strings.TrimPrefix(header.Get("Authorization"), "Bearer ")
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	ro := routeOf(r)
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
	case routeOtherRead:
		http.NotFound(w, r)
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

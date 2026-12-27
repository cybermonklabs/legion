package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// The R9T rig drives the merge-state Reader and Listener over the real githubapp client against a
// counting fake GitHub. A token sees only the repositories added to its installation before it was
// minted. Hooks run inside a GitHub call, so an event can land while that call is in flight.

type r9tBucket struct {
	mu       sync.Mutex
	revision uint64
	values   map[string]r9tValue
}

type r9tValue struct {
	value    []byte
	revision uint64
}

func (b *r9tBucket) Get(key string) ([]byte, uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.values[key]
	if !ok {
		return nil, 0, nats.ErrKeyNotFound
	}
	return slices.Clone(v.value), v.revision, nil
}

func (b *r9tBucket) Create(key string, value []byte) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.values[key]; ok {
		return 0, nats.ErrKeyExists
	}
	b.revision++
	b.values[key] = r9tValue{value: slices.Clone(value), revision: b.revision}
	return b.revision, nil
}

func (b *r9tBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[key]; !ok || v.revision != last {
		return 0, nats.ErrKeyRevisionMismatch
	}
	b.revision++
	b.values[key] = r9tValue{value: slices.Clone(value), revision: b.revision}
	return b.revision, nil
}

func (b *r9tBucket) Delete(key string, revision uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[key]; ok && v.revision <= revision {
		delete(b.values, key)
	}
	return nil
}

func (b *r9tBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	b.mu.Lock()
	keys := make([]string, 0, len(b.values))
	for key := range b.values {
		if r9tSubjectMatch(filter, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	values := make([][]byte, len(keys))
	for i, key := range keys {
		values[i] = slices.Clone(b.values[key].value)
	}
	b.mu.Unlock()
	for i, key := range keys {
		if err := visit(key, values[i]); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func r9tSubjectMatch(filter, key string) bool {
	f, k := strings.Split(filter, "."), strings.Split(key, ".")
	for i, token := range f {
		if token == ">" {
			return len(k) > i
		}
		if i >= len(k) || (token != "*" && token != k[i]) {
			return false
		}
	}
	return len(f) == len(k)
}

type r9tSubscribers struct {
	mu   sync.Mutex
	subs map[mergestate.PullRequest][]string
}

func (s *r9tSubscribers) add(p mergestate.PullRequest, session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.subs[p], session) {
		s.subs[p] = append(s.subs[p], session)
	}
}

func (s *r9tSubscribers) Sessions(p mergestate.PullRequest) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.subs[p])
}

func (s *r9tSubscribers) Subscriptions() ([]mergestate.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []mergestate.Subscription
	for p, sessions := range s.subs {
		out = append(out, mergestate.Subscription{PullRequest: p, Sessions: slices.Clone(sessions)})
	}
	slices.SortFunc(out, func(a, b mergestate.Subscription) int {
		return strings.Compare(mergestate.Key(a.PullRequest), mergestate.Key(b.PullRequest))
	})
	return out, nil
}

type r9tNoPublisher struct{}

func (r9tNoPublisher) Publish(contracts.Envelope) error { return nil }

type r9tInstallation struct {
	login     string
	suspended bool
	repos     map[string]int
}

type r9tToken struct {
	installation int64
	minted       int
}

type r9tCall struct {
	Kind   string
	Repo   string
	Token  string
	Minted int
	Seq    int
	At     time.Duration
	Pass   int64
	Status int
	Agent  string
}

type r9tHook struct {
	kind  string
	when  func(r9tCall) bool
	run   func()
	fired atomic.Int32
}

type r9tWorld struct {
	t      *testing.T
	mu     sync.Mutex
	seq    int
	insts  map[int64]*r9tInstallation
	tokens map[string]r9tToken
	calls  []r9tCall
	hooks  []*r9tHook
	fault  func(r9tCall) int
	lag    map[string]time.Duration
	now    func() time.Duration
	pass   func() int64
}

func (w *r9tWorld) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return w.seq
}

func (w *r9tWorld) add(id int64, name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	w.insts[id].repos[name] = w.seq
	return w.seq
}

func (w *r9tWorld) remove(id int64, name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.insts[id].repos, name)
}

func (w *r9tWorld) suspend(id int64, suspended bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.insts[id].suspended = suspended
}

func (w *r9tWorld) setLag(repo string, until time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lag[repo] = until
}

func (w *r9tWorld) setFault(fault func(r9tCall) int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fault = fault
}

func (w *r9tWorld) arm(kind string, when func(r9tCall) bool, run func()) *r9tHook {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := &r9tHook{kind: kind, when: when, run: run}
	w.hooks = append(w.hooks, h)
	return h
}

func (w *r9tWorld) pick(match func(r9tCall) bool) []r9tCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []r9tCall
	for _, c := range w.calls {
		if match(c) {
			out = append(out, c)
		}
	}
	return out
}

func (w *r9tWorld) count(match func(r9tCall) bool) int { return len(w.pick(match)) }

func (w *r9tWorld) total() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.calls)
}

var r9tAlias = regexp.MustCompile(`p(\d+): pullRequest\(number: (\d+)\)`)

func (w *r9tWorld) serve(rw http.ResponseWriter, req *http.Request) {
	call := r9tCall{At: w.now(), Pass: w.pass(), Agent: req.UserAgent()}
	segments := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	var query string
	var id int64
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/graphql":
		call.Kind = "graphql"
		body, err := io.ReadAll(req.Body)
		if err != nil {
			w.t.Errorf("read a GraphQL request: %v", err)
		}
		var gql struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.Unmarshal(body, &gql); err != nil {
			w.t.Errorf("decode a GraphQL request: %v", err)
		}
		owner, _ := gql.Variables["owner"].(string)
		name, _ := gql.Variables["name"].(string)
		call.Repo, query = owner+"/"+name, gql.Query
	case req.Method == http.MethodGet && req.URL.Path == "/installation/repositories":
		call.Kind = "listing"
	case req.Method == http.MethodGet && req.URL.Path == "/app/installations":
		call.Kind = "app_installations"
	case len(segments) == 4 && req.Method == http.MethodPost && segments[0] == "app" && segments[1] == "installations" && segments[3] == "access_tokens":
		call.Kind = "mint"
		id, _ = strconv.ParseInt(segments[2], 10, 64)
	case len(segments) == 3 && req.Method == http.MethodGet && segments[0] == "app" && segments[1] == "installations":
		call.Kind = "app_installation"
		id, _ = strconv.ParseInt(segments[2], 10, 64)
	case len(segments) == 4 && req.Method == http.MethodGet && segments[0] == "repos" && segments[3] == "installation":
		call.Kind = "repo_installation"
		call.Repo = segments[1] + "/" + segments[2]
	default:
		githubtest.Unexpected(w.t, rw, req)
		return
	}
	bearer := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	w.mu.Lock()
	call.Seq = w.seq
	if token, ok := w.tokens[bearer]; ok {
		call.Token, call.Minted = bearer, token.minted
	}
	var fire *r9tHook
	for _, h := range w.hooks {
		if h.kind == call.Kind && h.fired.Load() == 0 && h.when(call) {
			h.fired.Add(1)
			fire = h
			break
		}
	}
	w.mu.Unlock()
	if fire != nil {
		fire.run()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	call.Status = w.answer(rw, req, &call, id, query)
	w.calls = append(w.calls, call)
}

func (w *r9tWorld) installationJSON(id int64) string {
	inst := w.insts[id]
	suspension := ""
	if inst.suspended {
		suspension = fmt.Sprintf(`"suspended_at":%q,`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf(`{"id":%d,"account":{"login":%q},%s"permissions":{"metadata":"read","pull_requests":"read"}}`, id, inst.login, suspension)
}

func (w *r9tWorld) answer(rw http.ResponseWriter, req *http.Request, call *r9tCall, id int64, query string) int {
	write := func(status int, body string) int {
		rw.WriteHeader(status)
		fmt.Fprint(rw, body)
		return status
	}
	switch call.Kind {
	case "app_installations":
		if page := req.URL.Query().Get("page"); page != "" && page != "1" {
			return write(http.StatusOK, `[]`)
		}
		ids := make([]int64, 0, len(w.insts))
		for id := range w.insts {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		rows := make([]string, len(ids))
		for i, id := range ids {
			rows[i] = w.installationJSON(id)
		}
		return write(http.StatusOK, "["+strings.Join(rows, ",")+"]")
	case "app_installation":
		if _, ok := w.insts[id]; !ok {
			return write(http.StatusNotFound, `{"message":"Not Found"}`)
		}
		return write(http.StatusOK, w.installationJSON(id))
	case "repo_installation":
		if until, lagging := w.lag[call.Repo]; lagging && call.At < until {
			return write(http.StatusNotFound, `{"message":"Not Found"}`)
		}
		for id, inst := range w.insts {
			if _, ok := inst.repos[call.Repo]; ok {
				return write(http.StatusOK, w.installationJSON(id))
			}
		}
		return write(http.StatusNotFound, `{"message":"Not Found"}`)
	case "mint":
		inst, ok := w.insts[id]
		if !ok {
			return write(http.StatusNotFound, `{"message":"Not Found"}`)
		}
		if inst.suspended {
			return write(http.StatusForbidden, `{"message":"This installation has been suspended"}`)
		}
		w.seq++
		token := fmt.Sprintf("ghs_r9t_%d", w.seq)
		w.tokens[token] = r9tToken{installation: id, minted: w.seq}
		call.Token, call.Minted = token, w.seq
		return write(http.StatusCreated, fmt.Sprintf(`{"token":%q,"expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`,
			token, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)))
	}
	if call.Token == "" {
		return write(http.StatusUnauthorized, `{"message":"Bad credentials"}`)
	}
	token := w.tokens[call.Token]
	inst := w.insts[token.installation]
	if inst.suspended {
		return write(http.StatusForbidden, `{"message":"This installation has been suspended"}`)
	}
	visible := func(repo string) bool {
		added, ok := inst.repos[repo]
		return ok && added < token.minted
	}
	if w.fault != nil {
		if status := w.fault(*call); status != 0 {
			return write(status, `{"message":"Server Error"}`)
		}
	}
	if call.Kind == "listing" {
		var rows []map[string]string
		if page := req.URL.Query().Get("page"); page == "" || page == "1" {
			names := make([]string, 0, len(inst.repos))
			for name := range inst.repos {
				if visible(name) {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			for _, name := range names {
				rows = append(rows, map[string]string{"full_name": name})
			}
		}
		body, err := json.Marshal(map[string]any{"total_count": len(rows), "repositories": rows})
		if err != nil {
			w.t.Error(err)
		}
		return write(http.StatusOK, string(body))
	}
	if !visible(call.Repo) {
		return write(http.StatusOK, fmt.Sprintf(`{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name '%s'."}]}`, call.Repo))
	}
	var pulls []string
	for _, m := range r9tAlias.FindAllStringSubmatch(query, -1) {
		pulls = append(pulls, fmt.Sprintf(`"p%s":{"number":%s,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}`, m[1], m[2]))
	}
	return write(http.StatusOK, `{"data":{"repository":{`+strings.Join(pulls, ",")+`}}}`)
}

type r9tRig struct {
	t        *testing.T
	ctx      context.Context
	w        *r9tWorld
	base     string
	bucket   *r9tBucket
	subs     *r9tSubscribers
	listener *mergestate.Listener
	reader   *mergestate.Reader
	clock    atomic.Int64
	start    time.Time
	passN    atomic.Int64
}

func newR9tRig(t *testing.T, insts map[int64]*r9tInstallation) *r9tRig {
	t.Helper()
	r := &r9tRig{t: t, ctx: t.Context(), start: time.Unix(1_800_000_000, 0)}
	r.clock.Store(r.start.UnixMilli())
	r.w = &r9tWorld{t: t, insts: insts, tokens: map[string]r9tToken{}, lag: map[string]time.Duration{},
		now: r.elapsed, pass: r.passN.Load}
	r.base = githubtest.Server(t, githubtest.Spec{Handle: r.w.serve})
	r.bucket = &r9tBucket{values: map[string]r9tValue{}}
	r.subs = &r9tSubscribers{subs: map[mergestate.PullRequest][]string{}}
	quiet := slog.New(slog.DiscardHandler)
	r.listener = &mergestate.Listener{Bucket: r.bucket, Subscribers: r.subs, Publisher: r9tNoPublisher{}, Log: quiet, Now: r.now}
	r.reader = r.newReader("r9t-a")
	return r
}

func (r *r9tRig) newReader(agent string) *mergestate.Reader {
	_, pem := githubtest.Key(r.t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.r9t", PEM: pem}, r.base, githubapp.WithUserAgent(agent))
	if err != nil {
		r.t.Fatal(err)
	}
	return &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) { return r.bucket, nil },
		GitHub: r9tMergeStates(client),
		Now:    r.now,
		Log:    slog.New(slog.DiscardHandler),
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(r9tCatalog(client))
		},
	}
}

func (r *r9tRig) now() time.Time { return time.UnixMilli(r.clock.Load()) }

func (r *r9tRig) elapsed() time.Duration { return r.now().Sub(r.start) }

// step is one pass of the reader at the current time, after the listener's subscriber scan when
// the scan's ticker is due, then the clock moves one pass on.
func (r *r9tRig) step() {
	if r.elapsed()%mergestate.ScanInterval == 0 {
		if err := r.listener.Scan(); err != nil {
			r.t.Errorf("scan at %s: %v", r.elapsed(), err)
		}
	}
	r.passN.Add(1)
	r.reader.Pass(r.ctx)
	r.clock.Add(mergestate.PassInterval.Milliseconds())
}

func (r *r9tRig) run(d time.Duration) {
	for end := r.elapsed() + d; r.elapsed() < end; {
		r.step()
	}
}

func (r *r9tRig) observe(event string, body map[string]any) {
	if err := r.listener.Observe(r.ctx, event, body); err != nil {
		r.t.Errorf("observe %s at %s: %v", event, r.elapsed(), err)
	}
}

func (r *r9tRig) state(p mergestate.PullRequest) map[string]any {
	value, _, err := r.bucket.Get(mergestate.Key(p))
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(value, &m); err != nil {
		r.t.Fatal(err)
	}
	return m
}

func r9tBool(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

// r9tShow prints the fields of a record a reader judges the freshness and wait model by; fields a
// release does not write print as absent.
func r9tShow(m map[string]any) string {
	if m == nil {
		return "no record"
	}
	var parts []string
	for _, key := range []string{"owed", "owed_seq", "resolved", "awaits_event", "next_read_at", "installation_retries", "fresh_read", "install_seq", "token_seq", "claim"} {
		if v, ok := m[key]; ok {
			if key == "next_read_at" {
				parts = append(parts, fmt.Sprintf("%s=+%s", key, time.Duration(int64(v.(float64))-1_800_000_000_000)*time.Millisecond))
				continue
			}
			parts = append(parts, fmt.Sprintf("%s=%v", key, v))
		}
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func r9tInstallationEvent(action string) (string, map[string]any) {
	return "installation", map[string]any{"action": action, "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}}}
}

func r9tAdded(names ...string) (string, map[string]any) {
	added := make([]any, len(names))
	for i, name := range names {
		added[i] = map[string]any{"name": name, "full_name": "acme/" + name}
	}
	return "installation_repositories", map[string]any{"action": "added",
		"installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}}, "repositories_added": added}
}

func r9tSynchronize(repo string, number int) (string, map[string]any) {
	return "pull_request", map[string]any{"action": "synchronize", "repository": map[string]any{"name": repo, "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{"number": float64(number), "state": "open", "base": map[string]any{"ref": "main"}}}
}

func r9tKind(kind string) func(r9tCall) bool {
	return func(c r9tCall) bool { return c.Kind == kind && c.Status/100 == 2 }
}

func r9tAnd(preds ...func(r9tCall) bool) func(r9tCall) bool {
	return func(c r9tCall) bool {
		for _, p := range preds {
			if !p(c) {
				return false
			}
		}
		return true
	}
}

func r9tAfter(seq int) func(r9tCall) bool { return func(c r9tCall) bool { return c.Seq >= seq } }

func r9tMintedAfter(seq int) func(r9tCall) bool {
	return func(c r9tCall) bool { return c.Minted > seq }
}

func r9tMintedBefore(seq int) func(r9tCall) bool {
	return func(c r9tCall) bool { return c.Minted > 0 && c.Minted < seq }
}

// TestR9TTopicEventDuringFreshListing is finding H on the topic path: an `added` event lands
// inside the listing that the unsuspend's wake made with a token minted after the unsuspend. That
// token cannot see the added repository, so the topic resolves only through a listing with a
// token minted after the add.
func TestR9TTopicEventDuringFreshListing(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", suspended: true, repos: map[string]int{"acme/site": 0}}})
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "2", TopicOnly: true}
	canonical := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "2"}
	r.subs.add(topic, "s1")
	r.run(3 * time.Minute)
	before := r.state(topic)
	if before == nil || r9tBool(before, "resolved") {
		t.Fatalf("UNKNOWN: before the unsuspend the topic is %s, want an unresolved record", r9tShow(before))
	}
	r.w.suspend(7, false)
	unsuspend := r.w.mark()
	var add atomic.Int64
	hook := r.w.arm("listing", r9tMintedAfter(unsuspend), func() {
		add.Store(int64(r.w.add(7, "acme/newrepo")))
		r.observe(r9tAdded("newrepo"))
	})
	r.observe(r9tInstallationEvent("unsuspend"))
	r.run(3 * mergestate.PassInterval)
	if hook.fired.Load() != 1 {
		t.Fatalf("UNKNOWN: no listing with a token minted after the unsuspend within 3 passes (calls since: %d listings), so the added event was never delivered inside a fresh listing; topic %s",
			r.w.count(r9tAnd(r9tKind("listing"), r9tAfter(unsuspend))), r9tShow(r.state(topic)))
	}
	added := int(add.Load())
	resolved3 := r9tBool(r.state(topic), "resolved")
	postAdd3 := r.w.count(r9tAnd(r9tKind("listing"), r9tMintedAfter(added)))
	mintsAdd3 := r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(added)))
	state3 := r9tShow(r.state(topic))
	r.run(10*time.Minute - 3*mergestate.PassInterval)
	t.Logf("R9T H-topic: within 3 passes of the add: resolved=%t listings-on-post-add-token=%d mints-after-add=%d topic=%s | at 10 min: resolved=%t listings-after-unsuspend=%d (post-add token %d) mints-after-unsuspend=%d canonical=%s topic=%s",
		resolved3, postAdd3, mintsAdd3, state3, r9tBool(r.state(topic), "resolved"),
		r.w.count(r9tAnd(r9tKind("listing"), r9tAfter(unsuspend))), r.w.count(r9tAnd(r9tKind("listing"), r9tMintedAfter(added))),
		r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(unsuspend))), r9tShow(r.state(canonical)), r9tShow(r.state(topic)))
	if !resolved3 || postAdd3 != 1 || mintsAdd3 != 1 {
		t.Errorf("H (topic): within 3 passes of an added event delivered inside the fresh listing, resolved=%t with %d listings and %d mints on a token minted after the add; want resolved, 1 and 1",
			resolved3, postAdd3, mintsAdd3)
	}
}

// TestR9TCanonicalEventDuringFreshRead is finding H on the canonical path: after an unsuspend the
// fresh read of acme/newrepo#2 holds a token minted after the unsuspend, and an `added` event for
// the repository lands inside that query, which the token cannot see. The installation lookup
// GitHub answers after the add can lag it.
func TestR9TCanonicalEventDuringFreshRead(t *testing.T) {
	t.Parallel()
	for _, lag := range []time.Duration{0, 10 * time.Minute} {
		t.Run(fmt.Sprintf("installation lookup lags the add by %s", lag), func(t *testing.T) {
			t.Parallel()
			r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/site": 0, "acme/newrepo": 0}}})
			p := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "2"}
			r.subs.add(p, "s1")
			r.run(time.Minute)
			if s := r.state(p); s == nil || r9tBool(s, "owed") {
				t.Fatalf("UNKNOWN: the first read did not settle the record: %s", r9tShow(s))
			}
			r.w.suspend(7, true)
			r.w.remove(7, "acme/newrepo")
			r.observe(r9tSynchronize("newrepo", 2))
			r.run(3 * time.Minute)
			if s := r.state(p); !r9tBool(s, "owed") {
				t.Fatalf("UNKNOWN: the push during the suspension left no owed read: %s", r9tShow(s))
			}
			r.w.suspend(7, false)
			unsuspend := r.w.mark()
			var add atomic.Int64
			hook := r.w.arm("graphql", r9tAnd(r9tMintedAfter(unsuspend), func(c r9tCall) bool { return c.Repo == "acme/newrepo" }), func() {
				add.Store(int64(r.w.add(7, "acme/newrepo")))
				if lag > 0 {
					r.w.setLag("acme/newrepo", r.elapsed()+lag)
				}
				r.observe(r9tAdded("newrepo"))
			})
			r.observe(r9tInstallationEvent("unsuspend"))
			r.run(3 * mergestate.PassInterval)
			if hook.fired.Load() != 1 {
				t.Fatalf("UNKNOWN: no query with a token minted after the unsuspend within 3 passes, so the added event was never delivered inside a fresh read; record %s", r9tShow(r.state(p)))
			}
			added := int(add.Load())
			read3 := !r9tBool(r.state(p), "owed")
			postAdd3 := r.w.count(r9tAnd(r9tKind("graphql"), r9tMintedAfter(added)))
			state3 := r9tShow(r.state(p))
			r.run(10*time.Minute - 3*mergestate.PassInterval)
			first := r.w.pick(r9tAnd(r9tKind("graphql"), r9tMintedAfter(added)))
			hooked := r.w.pick(r9tAnd(r9tKind("graphql"), r9tAfter(unsuspend)))
			at := "none"
			if len(first) > 0 && len(hooked) > 0 {
				at = (first[0].At - hooked[0].At).String()
			}
			t.Logf("R9T H-canonical lag=%s: within 3 passes of the add: read=%t queries-on-post-add-token=%d record=%s | at 10 min: read=%t first-post-add-query=+%s queries-after-unsuspend=%d (pre-add token %d) mints-after-unsuspend=%d lookups-after-unsuspend=%d record=%s",
				lag, read3, postAdd3, state3, !r9tBool(r.state(p), "owed"), at,
				r.w.count(r9tAnd(r9tKind("graphql"), r9tAfter(unsuspend))), r.w.count(r9tAnd(r9tKind("graphql"), r9tAfter(unsuspend), r9tMintedBefore(added))),
				r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(unsuspend))), r.w.count(func(c r9tCall) bool { return c.Kind == "repo_installation" && c.Seq >= unsuspend }),
				r9tShow(r.state(p)))
			if !read3 || postAdd3 != 1 {
				t.Errorf("H (canonical): within 3 passes of an added event delivered inside the fresh query, read=%t with %d queries on a token minted after the add; want read with 1", read3, postAdd3)
			}
		})
	}
}

// TestR9TSixParkedOneUnsuspend is B1: six pull requests of one repository wait for their
// installation, and one unsuspend wakes all six.
func TestR9TSixParkedOneUnsuspend(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/site": 0}}})
	var prs []mergestate.PullRequest
	for n := 1; n <= 6; n++ {
		p := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: strconv.Itoa(n)}
		prs = append(prs, p)
		r.subs.add(p, "s1")
	}
	r.run(time.Minute)
	r.w.suspend(7, true)
	for n := 1; n <= 6; n++ {
		r.observe(r9tSynchronize("site", n))
	}
	r.run(3 * time.Minute)
	for _, p := range prs {
		if s := r.state(p); !r9tBool(s, "owed") {
			t.Fatalf("UNKNOWN: #%s is not owed before the unsuspend (%s), so the unsuspend wakes no parked read", p.Number, r9tShow(s))
		}
	}
	r.w.suspend(7, false)
	unsuspend := r.w.mark()
	r.observe(r9tInstallationEvent("unsuspend"))
	r.run(time.Minute)
	mints := r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(unsuspend)))
	queries := r.w.count(r9tAnd(r9tKind("graphql"), r9tAfter(unsuspend)))
	preEvent := r.w.count(r9tAnd(func(c r9tCall) bool { return c.Kind == "graphql" }, r9tAfter(unsuspend), r9tMintedBefore(unsuspend)))
	var unread []string
	for _, p := range prs {
		if r9tBool(r.state(p), "owed") {
			unread = append(unread, "#"+p.Number)
		}
	}
	t.Logf("R9T B1: within 1 min of the unsuspend: mints=%d queries=%d pre-event-queries=%d unread=%v #1=%s #6=%s",
		mints, queries, preEvent, unread, r9tShow(r.state(prs[0])), r9tShow(r.state(prs[5])))
	if mints != 1 || queries != 2 || preEvent != 0 || len(unread) != 0 {
		t.Errorf("B1: one unsuspend for six parked pull requests gave mints %d, queries %d, pre-event queries %d, unread %v; want 1, 2, 0, none",
			mints, queries, preEvent, unread)
	}
}

// TestR9TOneAddedWakesTopicAndParkedRecord is B2: one `added` names a waiting topic's repository
// and a parked pull request's repository of the same installation.
func TestR9TOneAddedWakesTopicAndParkedRecord(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "3", TopicOnly: true}
	resolved := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "3"}
	site := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	r.subs.add(topic, "s1")
	r.subs.add(site, "s1")
	r.run(3 * time.Minute)
	if s := r.state(topic); s == nil || r9tBool(s, "resolved") {
		t.Fatalf("UNKNOWN: before the add the topic is %s, want unresolved", r9tShow(s))
	}
	if s := r.state(site); !r9tBool(s, "owed") {
		t.Fatalf("UNKNOWN: before the add acme/site#1 is %s, want owed", r9tShow(s))
	}
	r.w.add(7, "acme/newrepo")
	r.w.add(7, "acme/site")
	event := r.w.mark()
	r.observe(r9tAdded("newrepo", "site"))
	r.run(time.Minute)
	mints := r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(event)))
	listings := r.w.pick(r9tAnd(r9tKind("listing"), r9tAfter(event)))
	perPass := map[int64]int{}
	most := 0
	for _, c := range listings {
		perPass[c.Pass]++
		most = max(most, perPass[c.Pass])
	}
	queries := r.w.count(r9tAnd(r9tKind("graphql"), r9tAfter(event)))
	preEvent := r.w.count(r9tAnd(func(c r9tCall) bool { return c.Kind == "graphql" || c.Kind == "listing" }, r9tAfter(event), r9tMintedBefore(event)))
	topicResolved, siteRead, newRead := r9tBool(r.state(topic), "resolved"), !r9tBool(r.state(site), "owed"), r.state(resolved) != nil && !r9tBool(r.state(resolved), "owed")
	t.Logf("R9T B2: within 1 min of one added naming both: mints=%d listings=%d most-listings-in-a-pass=%d queries=%d pre-event-calls=%d topic-resolved=%t site#1-read=%t newrepo#3-read=%t lookups=%d",
		mints, len(listings), most, queries, preEvent, topicResolved, siteRead, newRead,
		r.w.count(func(c r9tCall) bool { return c.Kind == "repo_installation" && c.Seq >= event }))
	if mints != 1 || len(listings) != 1 || preEvent != 0 || !topicResolved || !siteRead || !newRead {
		t.Errorf("B2: mints %d, listings %d, pre-event calls %d, topic resolved %t, site#1 read %t, newrepo#3 read %t; want 1, 1, 0, true, true, true",
			mints, len(listings), preEvent, topicResolved, siteRead, newRead)
	}
}

// TestR9TTwoReadersOneTopic is B3: a second Dispatch process, with its own client, runs its pass
// while the first one's fresh listing for the woken topic is in flight.
func TestR9TTwoReadersOneTopic(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "4", TopicOnly: true}
	r.subs.add(topic, "s1")
	r.run(3 * time.Minute)
	if s := r.state(topic); s == nil || r9tBool(s, "resolved") {
		t.Fatalf("UNKNOWN: before the add the topic is %s, want unresolved", r9tShow(s))
	}
	other := r.newReader("r9t-b")
	r.w.add(7, "acme/newrepo")
	event := r.w.mark()
	hook := r.w.arm("listing", func(c r9tCall) bool { return c.Seq >= event && !strings.Contains(c.Agent, "r9t-b") }, func() {
		other.Pass(r.ctx)
	})
	r.observe(r9tAdded("newrepo"))
	r.run(time.Minute)
	if hook.fired.Load() != 1 {
		t.Fatalf("UNKNOWN: the first reader made no listing after the add, so the second reader's pass never ran inside it; topic %s", r9tShow(r.state(topic)))
	}
	listings := r.w.count(r9tAnd(r9tKind("listing"), r9tAfter(event)))
	byB := r.w.count(r9tAnd(r9tKind("listing"), r9tAfter(event), func(c r9tCall) bool { return strings.Contains(c.Agent, "r9t-b") }))
	mints := r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(event)))
	t.Logf("R9T B3: after one added with two readers: listings=%d (second reader %d) mints=%d topic=%s",
		listings, byB, mints, r9tShow(r.state(topic)))
	if listings != 1 || mints != 1 || !r9tBool(r.state(topic), "resolved") {
		t.Errorf("B3: two readers made %d listings and %d mints for one woken topic (resolved %t); want 1, 1, resolved", listings, mints, r9tBool(r.state(topic), "resolved"))
	}
}

// TestR9TStaleTopicFirstThenFreshTopicListsOnce is B4: in one pass a topic that needs no fresh
// token (a new session) sorts before a topic an `added` woke, on one installation.
func TestR9TStaleTopicFirstThenFreshTopicListsOnce(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
	a := mergestate.PullRequest{Owner: "acme", Repo: "a", Number: "1", TopicOnly: true}
	b := mergestate.PullRequest{Owner: "acme", Repo: "b", Number: "1", TopicOnly: true}
	r.subs.add(a, "s1")
	r.subs.add(b, "s1")
	r.run(3 * time.Minute)
	r.w.add(7, "acme/b")
	event := r.w.mark()
	r.observe(r9tAdded("b"))
	r.subs.add(a, "s2")
	if err := r.listener.Scan(); err != nil {
		t.Fatal(err)
	}
	nowMs := float64(r.now().UnixMilli())
	for _, p := range []mergestate.PullRequest{a, b} {
		s := r.state(p)
		if next, _ := s["next_read_at"].(float64); s == nil || !r9tBool(s, "owed") || r9tBool(s, "resolved") || next > nowMs {
			t.Fatalf("UNKNOWN: before the pass topic %s is %s, want owed, unresolved and due", p.Repo, r9tShow(s))
		}
	}
	pass := r.passN.Add(1)
	r.reader.Pass(r.ctx)
	inPass := r.w.pick(r9tAnd(r9tKind("listing"), func(c r9tCall) bool { return c.Pass == pass }))
	var tokens []string
	for _, c := range inPass {
		tokens = append(tokens, fmt.Sprintf("minted@%d(event@%d)", c.Minted, event))
	}
	t.Logf("R9T B4: one pass with stale topic a sorted first and fresh topic b: listings=%d %v topic-b=%s topic-a=%s",
		len(inPass), tokens, r9tShow(r.state(b)), r9tShow(r.state(a)))
	if len(inPass) != 1 || !r9tBool(r.state(b), "resolved") {
		t.Errorf("B4: the pass listed the installation %d times (topic b resolved %t); want 1 and resolved", len(inPass), r9tBool(r.state(b), "resolved"))
	}
}

// TestR9TStaleFailureDoesNotDelayNewerRead is A6 on the real path: an event that owes a newer read
// lands inside a query GitHub answers 502.
func TestR9TStaleFailureDoesNotDelayNewerRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event func() (string, map[string]any)
		fresh bool
	}{
		{"a push", func() (string, map[string]any) { return r9tSynchronize("site", 1) }, false},
		{"an installation event", func() (string, map[string]any) { return r9tInstallationEvent("created") }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/site": 0}}})
			p := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "1"}
			r.subs.add(p, "s1")
			r.run(time.Minute)
			if s := r.state(p); s == nil || r9tBool(s, "owed") {
				t.Fatalf("UNKNOWN: the first read did not settle the record: %s", r9tShow(s))
			}
			owe := r.w.mark()
			r.observe(r9tSynchronize("site", 1))
			var event atomic.Int64
			hook := r.w.arm("graphql", r9tAfter(owe), func() {
				event.Store(int64(r.w.mark()))
				r.observe(row.event())
			})
			faulted := false
			r.w.setFault(func(c r9tCall) int {
				if !faulted && c.Kind == "graphql" && c.Seq >= owe {
					faulted = true
					return http.StatusBadGateway
				}
				return 0
			})
			r.run(time.Minute)
			failed := r.w.pick(func(c r9tCall) bool { return c.Kind == "graphql" && c.Status == http.StatusBadGateway })
			if hook.fired.Load() != 1 || len(failed) != 1 {
				t.Fatalf("UNKNOWN: hook fired %d times and %d queries answered 502, want 1 and 1; record %s", hook.fired.Load(), len(failed), r9tShow(r.state(p)))
			}
			t502 := failed[0].At
			later := r.w.pick(func(c r9tCall) bool { return c.Kind == "graphql" && c.At > t502 })
			within := 0
			next, nextFresh := "none", false
			for i, c := range later {
				if c.At <= t502+mergestate.PassInterval {
					within++
				}
				if i == 0 {
					next, nextFresh = "+"+(c.At-t502).String(), c.Minted > int(event.Load())
				}
			}
			t.Logf("R9T A6 %s: queries in (502, 502+5s]=%d next-query=%s next-on-post-event-token=%t mints-after-event=%d record=%s",
				row.name, within, next, nextFresh, r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(int(event.Load())))), r9tShow(r.state(p)))
			if within != 1 || (row.fresh && !nextFresh) || r9tBool(r.state(p), "owed") {
				t.Errorf("A6 (%s): %d queries in the pass after the stale 502 (next %s, post-event token %t, owed %t); want 1 at the next pass%s and read",
					row.name, within, next, nextFresh, r9tBool(r.state(p), "owed"), map[bool]string{true: " with a post-event token", false: ""}[row.fresh])
			}
		})
	}
}

// TestR9TTwoProcessesKeepTheirOwnTokens is the reviewer's G1: two Dispatch processes cache their
// own installation tokens. Process A mints after an `added` event and its listing or query answers
// 502 after the mint; process B, whose cached token predates the event, takes the retry.
func TestR9TTwoProcessesKeepTheirOwnTokens(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pull mergestate.PullRequest
		kind string
	}{
		{"topic listing", mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "5", TopicOnly: true}, "listing"},
		{"canonical query", mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "6"}, "graphql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
			warm := mergestate.PullRequest{Owner: "acme", Repo: "other", Number: "1"}
			r.subs.add(row.pull, "s1")
			r.subs.add(warm, "s1")
			r.run(3 * time.Minute)
			if s := r.state(row.pull); s == nil || r9tBool(s, "resolved") || (!row.pull.TopicOnly && !r9tBool(s, "owed")) {
				t.Fatalf("UNKNOWN: before the add %s is %s, want an unread record", row.name, r9tShow(s))
			}
			other := r.newReader("r9t-b")
			r.observe(r9tSynchronize("other", 1))
			r.passN.Add(1)
			other.Pass(r.ctx)
			if r.w.count(r9tAnd(r9tKind("mint"), func(c r9tCall) bool { return strings.Contains(c.Agent, "r9t-b") })) != 1 {
				t.Fatalf("UNKNOWN: process B cached no token before the add")
			}
			r.w.add(7, "acme/newrepo")
			event := r.w.mark()
			faulted := false
			r.w.setFault(func(c r9tCall) int {
				if !faulted && c.Kind == row.kind && c.Minted > event {
					faulted = true
					return http.StatusBadGateway
				}
				return 0
			})
			r.observe(r9tAdded("newrepo"))
			r.passN.Add(1)
			r.reader.Pass(r.ctx)
			if n := r.w.count(func(c r9tCall) bool { return c.Status == http.StatusBadGateway }); n != 1 {
				t.Fatalf("UNKNOWN: process A's call after its mint answered 502 %d times, want 1; record %s", n, r9tShow(r.state(row.pull)))
			}
			r.clock.Add(mergestate.PassInterval.Milliseconds())
			for end := r.elapsed() + time.Minute; r.elapsed() < end; {
				if r.elapsed()%mergestate.ScanInterval == 0 {
					if err := r.listener.Scan(); err != nil {
						t.Error(err)
					}
				}
				r.passN.Add(1)
				other.Pass(r.ctx)
				r.clock.Add(mergestate.PassInterval.Milliseconds())
			}
			preEvent := r.w.count(r9tAnd(func(c r9tCall) bool { return c.Kind == row.kind && c.Status/100 == 2 }, r9tAfter(event), r9tMintedBefore(event)))
			done := r9tBool(r.state(row.pull), "resolved") || (!row.pull.TopicOnly && !r9tBool(r.state(row.pull), "owed"))
			t.Logf("R9T G1 %s: after A's 502 behind its post-event mint, B's calls with its pre-event token=%d B's mints=%d done-within-1-min=%t record=%s",
				row.name, preEvent, r.w.count(r9tAnd(r9tKind("mint"), r9tMintedAfter(event), func(c r9tCall) bool { return strings.Contains(c.Agent, "r9t-b") })),
				done, r9tShow(r.state(row.pull)))
			if preEvent != 0 {
				t.Errorf("G1 (%s): process B made %d calls with a token minted before the event; want 0", row.name, preEvent)
			}
		})
	}
}

// TestR9TResolvedCanonicalReadByTheOtherProcess: process A resolves a topic an `added` woke, with
// a token it minted after the event, and writes the canonical record owed; process B, whose cached
// token predates the event, takes that record's first read.
func TestR9TResolvedCanonicalReadByTheOtherProcess(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "7", TopicOnly: true}
	canonical := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "7"}
	warm := mergestate.PullRequest{Owner: "acme", Repo: "other", Number: "1"}
	r.subs.add(topic, "s1")
	r.subs.add(warm, "s1")
	r.run(3 * time.Minute)
	other := r.newReader("r9t-b")
	r.observe(r9tSynchronize("other", 1))
	r.passN.Add(1)
	other.Pass(r.ctx)
	if r.w.count(r9tAnd(r9tKind("mint"), func(c r9tCall) bool { return strings.Contains(c.Agent, "r9t-b") })) != 1 {
		t.Fatalf("UNKNOWN: process B cached no token before the add")
	}
	r.w.add(7, "acme/newrepo")
	event := r.w.mark()
	r.observe(r9tAdded("newrepo"))
	r.passN.Add(1)
	r.reader.Pass(r.ctx)
	if s := r.state(canonical); !r9tBool(r.state(topic), "resolved") || !r9tBool(s, "owed") {
		t.Fatalf("UNKNOWN: process A's pass left the topic %s and the canonical record %s, want resolved and owed", r9tShow(r.state(topic)), r9tShow(s))
	}
	for end := r.elapsed() + time.Minute; r.elapsed() < end; {
		r.clock.Add(mergestate.PassInterval.Milliseconds())
		r.passN.Add(1)
		other.Pass(r.ctx)
		r.passN.Add(1)
		r.reader.Pass(r.ctx)
	}
	preEvent := r.w.count(r9tAnd(r9tKind("graphql"), r9tAfter(event), r9tMintedBefore(event), func(c r9tCall) bool { return c.Repo == "acme/newrepo" }))
	read := r.w.pick(func(c r9tCall) bool {
		return c.Kind == "graphql" && c.Repo == "acme/newrepo" && c.Status == http.StatusOK && c.Minted > event
	})
	t.Logf("R9T G1c: B's queries of the resolved acme/newrepo#7 with its pre-event token=%d post-event queries=%d lookups=%d canonical=%s",
		preEvent, len(read), r.w.count(func(c r9tCall) bool { return c.Kind == "repo_installation" && c.Seq >= event }), r9tShow(r.state(canonical)))
	if preEvent != 0 {
		t.Errorf("G1c: %d queries of the canonical record a resolution wrote used a token minted before the event; want 0", preEvent)
	}
}

// r9tMainListings is the installation listings main 9d3ea867 makes in the replay below, the bound
// the head must not pass.
const r9tMainListings = 37

// TestR9TResolverRESTReplay is the counted 6-hour replay: three topics on owner acme name no
// installed repository; an added for an unrelated repository lands at 1 h and an added for topic
// 1's repository at 3 h.
func TestR9TResolverRESTReplay(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
	for _, repo := range []string{"t1", "t2", "t3"} {
		r.subs.add(mergestate.PullRequest{Owner: "acme", Repo: repo, Number: "1", TopicOnly: true}, "s1")
	}
	for r.elapsed() <= 6*time.Hour {
		switch r.elapsed() {
		case time.Hour:
			r.w.add(7, "acme/unrelated")
			r.observe(r9tAdded("unrelated"))
		case 3 * time.Hour:
			r.w.add(7, "acme/t1")
			r.observe(r9tAdded("t1"))
		}
		r.step()
	}
	listings := r.w.pick(r9tKind("listing"))
	var minutes []string
	for _, c := range listings {
		minutes = append(minutes, strconv.FormatFloat(c.At.Minutes(), 'f', -1, 64))
	}
	appListings := r.w.count(r9tKind("app_installations"))
	lookups := r.w.count(func(c r9tCall) bool { return c.Kind == "repo_installation" || c.Kind == "app_installation" })
	mints := r.w.count(r9tKind("mint"))
	queries := r.w.count(r9tKind("graphql"))
	t.Logf("R9T B6 replay 6h: installation-listings=%d at minutes %v | app-installation-listings=%d app-scope-lookups=%d mints=%d graphql=%d all-requests=%d t1=%s t2=%s",
		len(listings), minutes, appListings, lookups, mints, queries, r.w.total(),
		r9tShow(r.state(mergestate.PullRequest{Owner: "acme", Repo: "t1", Number: "1", TopicOnly: true})),
		r9tShow(r.state(mergestate.PullRequest{Owner: "acme", Repo: "t2", Number: "1", TopicOnly: true})))
	if len(listings) == 0 {
		t.Fatalf("UNKNOWN: the replay made no installation listing")
	}
	if len(listings) > r9tMainListings {
		t.Errorf("B6: %d installation listings in the replay; main makes %d", len(listings), r9tMainListings)
	}
}

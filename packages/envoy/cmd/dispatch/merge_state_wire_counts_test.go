package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

const (
	wireAPIBase  = "https://api.github.test"
	wireLookLate = 6 * time.Second
	wireStalls   = 10000
)

var mergeStateWireMain = map[string]struct{ total, charged int }{
	"github-failing-1h":    {41, 38},
	"unknown-30m0s":        {68, 66},
	"unknown-3h0m0s":       {386, 369},
	"uninstalled-topic-2h": {32, 9},
	"uninstalled-pull-2h":  {15, 15},
	"down-13h-fails":       {41, 38},
	"down-13h-answers":     {3, 3},
}

type wireCounts struct {
	total, notModified, mints, lookups, graphQL, catalog, writes, grantReads, refused int
	other                                                                             map[string]int
}

func wireKind(method, path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[1] == "installations" && parts[3] == "access_tokens":
		return "mint"
	case method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		return "lookup"
	case method == http.MethodPost && path == "/graphql":
		return "graphql"
	case method == http.MethodGet && (path == "/app/installations" || path == "/installation/repositories"):
		return "catalog"
	case method == http.MethodGet && len(parts) == 3 && parts[0] == "app" && parts[1] == "installations":
		return "grant"
	case parts[0] == "repos" && slices.Contains([]string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete}, method):
		return "write"
	}
	return "other"
}

func (c *wireCounts) add(method, path string, status int) {
	c.total++
	if status == http.StatusNotModified {
		c.notModified++
	}
	if status == http.StatusUnauthorized {
		c.refused++
	}
	switch wireKind(method, path) {
	case "mint":
		c.mints++
	case "lookup":
		c.lookups++
	case "graphql":
		c.graphQL++
	case "catalog":
		c.catalog++
	case "grant":
		c.grantReads++
	case "write":
		c.writes++
	default:
		if c.other == nil {
			c.other = map[string]int{}
		}
		c.other[method+" "+path]++
	}
}

func (c wireCounts) since(from wireCounts) wireCounts {
	out := wireCounts{
		total: c.total - from.total, notModified: c.notModified - from.notModified, mints: c.mints - from.mints,
		lookups: c.lookups - from.lookups, graphQL: c.graphQL - from.graphQL, catalog: c.catalog - from.catalog,
		writes: c.writes - from.writes, grantReads: c.grantReads - from.grantReads, refused: c.refused - from.refused,
		other: map[string]int{},
	}
	for key, n := range c.other {
		if d := n - from.other[key]; d != 0 {
			out.other[key] = d
		}
	}
	return out
}

func (c wireCounts) String() string {
	return fmt.Sprintf("total=%d not_modified=%d charged=%d mints=%d lookups=%d graphql=%d catalog=%d writes=%d grant_reads=%d refused=%d other=%v",
		c.total, c.notModified, c.total-c.notModified, c.mints, c.lookups, c.graphQL, c.catalog, c.writes, c.grantReads, c.refused, c.other)
}

type wireGitHub struct {
	mu           sync.Mutex
	counts       wireCounts
	unparsed     int
	installed    func(owner, repo string) bool
	graphQL      func() (status int, mergeable string)
	repositories []string
	tokens       map[string]time.Time
	minted       int
}

func newWireGitHub() *wireGitHub {
	return &wireGitHub{
		counts:    wireCounts{other: map[string]int{}},
		installed: func(string, string) bool { return true },
		graphQL:   func() (int, string) { return http.StatusOK, mergestate.Mergeable },
		tokens:    map[string]time.Time{},
	}
}

func (g *wireGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		read, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		body = read
	}
	w := httptest.NewRecorder()
	g.mu.Lock()
	g.serve(w, r, body)
	response := w.Result()
	g.counts.add(r.Method, r.URL.Path, response.StatusCode)
	g.mu.Unlock()
	response.Request = r
	return response, nil
}

func (g *wireGitHub) snapshot() wireCounts {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.counts
	out.other = maps.Clone(g.counts.other)
	return out
}

func (g *wireGitHub) setRepositories(names ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repositories = names
}

func (g *wireGitHub) unparsedQueries() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.unparsed
}

func wireInstallation(id int64) json.RawMessage {
	login := "acme"
	if id == 8 {
		login = "not-acme"
	}
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"app_id":1,"account":{"login":%q},"permissions":{"metadata":"read","pull_requests":"read"}}`, id, login))
}

func wireETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `W/"` + hex.EncodeToString(sum[:8]) + `"`
}

func (g *wireGitHub) answerGet(w http.ResponseWriter, r *http.Request, body []byte) {
	etag := wireETag(body)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (g *wireGitHub) answerPage(w http.ResponseWriter, r *http.Request, items []json.RawMessage, wrap func([]json.RawMessage) []byte) {
	query := r.URL.Query()
	perPage, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = 30
	}
	page, err := strconv.Atoi(query.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	last := max(1, (len(items)+perPage-1)/perPage)
	from, to := min(len(items), (page-1)*perPage), min(len(items), page*perPage)
	link := func(n int, rel string) string {
		return fmt.Sprintf(`<%s%s?page=%d&per_page=%d>; rel="%s"`, wireAPIBase, r.URL.Path, n, perPage, rel)
	}
	var links []string
	if page < last {
		links = append(links, link(page+1, "next"), link(last, "last"))
	}
	if page > 1 {
		links = append(links, link(1, "first"), link(page-1, "prev"))
	}
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	g.answerGet(w, r, wrap(items[from:to]))
}

func (g *wireGitHub) live(r *http.Request) bool {
	authorization := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok {
		token, _ = strings.CutPrefix(authorization, "token ")
	}
	expires, minted := g.tokens[token]
	return minted && time.Now().Before(expires)
}

func (g *wireGitHub) serve(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	}
	badCredentials := func() {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"message":"Bad credentials"}`)
	}
	installationID := func() (int64, bool) {
		id, err := strconv.ParseInt(parts[2], 10, 64)
		return id, err == nil && (id == 7 || id == 8)
	}
	switch wireKind(r.Method, r.URL.Path) {
	case "lookup":
		if !g.installed(parts[1], parts[2]) {
			notFound()
			return
		}
		g.answerGet(w, r, wireInstallation(7))
	case "grant":
		id, ok := installationID()
		if !ok {
			notFound()
			return
		}
		g.answerGet(w, r, wireInstallation(id))
	case "mint":
		id, ok := installationID()
		if !ok {
			notFound()
			return
		}
		g.minted++
		token := fmt.Sprintf("ghs_wire_%d_%d", id, g.minted)
		expires := time.Now().Add(time.Hour)
		g.tokens[token] = expires
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, token, expires.UTC().Format(time.RFC3339))
	case "catalog":
		if r.URL.Path == "/app/installations" {
			g.answerPage(w, r, []json.RawMessage{wireInstallation(7), wireInstallation(8)}, func(page []json.RawMessage) []byte {
				encoded, _ := json.Marshal(page)
				return encoded
			})
			return
		}
		if !g.live(r) {
			badCredentials()
			return
		}
		items := make([]json.RawMessage, len(g.repositories))
		for i, name := range g.repositories {
			owner, repo, _ := strings.Cut(name, "/")
			items[i] = json.RawMessage(fmt.Sprintf(`{"full_name":%q,"name":%q,"owner":{"login":%q}}`, name, repo, owner))
		}
		total := len(items)
		g.answerPage(w, r, items, func(page []json.RawMessage) []byte {
			encoded, _ := json.Marshal(map[string]any{"total_count": total, "repositories": page})
			return encoded
		})
	case "graphql":
		if !g.live(r) {
			badCredentials()
			return
		}
		status, mergeable := g.graphQL()
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		var asked struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(body, &asked)
		data := map[string]any{}
		for _, repository := range mergeQueryRepository.FindAllStringSubmatch(asked.Query, -1) {
			pulls := map[string]any{}
			for _, number := range mergeQueryPull.FindAllStringSubmatch(repository[4], -1) {
				n, _ := strconv.Atoi(number[1])
				pulls["p"+number[1]] = map[string]any{"number": n, "state": "OPEN", "headRefOid": "h", "baseRefName": "main", "mergeable": mergeable}
			}
			data[repository[1]] = pulls
		}
		if len(data) == 0 {
			g.unparsed++
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	default:
		notFound()
	}
}

type wireBucketValue struct {
	value    []byte
	revision uint64
}

type wireBucket struct {
	mu       sync.Mutex
	revision uint64
	values   map[string]wireBucketValue
}

func (b *wireBucket) Get(key string) ([]byte, uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.values[key]
	if !ok {
		return nil, 0, nats.ErrKeyNotFound
	}
	return slices.Clone(v.value), v.revision, nil
}

func (b *wireBucket) GetFromLeader(key string) ([]byte, uint64, error) { return b.Get(key) }

func (b *wireBucket) Create(key string, value []byte) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.values[key]; ok {
		return 0, nats.ErrKeyExists
	}
	b.revision++
	b.values[key] = wireBucketValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *wireBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[key]; !ok || v.revision != last {
		return 0, nats.ErrKeyRevisionMismatch
	}
	b.revision++
	b.values[key] = wireBucketValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *wireBucket) Delete(key string, revision uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[key]; ok && v.revision <= revision {
		delete(b.values, key)
	}
	return nil
}

func (b *wireBucket) Scan(_ context.Context, filter string, visit func(string, []byte) error) error {
	b.mu.Lock()
	values := maps.Clone(b.values)
	b.mu.Unlock()
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if wireKeyMatches(filter, key) {
			if err := visit(key, slices.Clone(values[key].value)); err != nil {
				return err
			}
		}
	}
	return nil
}

func wireKeyMatches(filter, key string) bool {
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

type wirePublisher struct{}

func (wirePublisher) Publish(contracts.Envelope) error { return nil }

type wireSubscribers map[mergestate.PullRequest][]string

func (s wireSubscribers) Sessions(p mergestate.PullRequest) []string { return s[p] }

func (s wireSubscribers) Subscriptions() ([]mergestate.Subscription, error) {
	var out []mergestate.Subscription
	for p, sessions := range s {
		out = append(out, mergestate.Subscription{PullRequest: p, Sessions: sessions})
	}
	return out, nil
}

type wireTopicSubscribers struct{ subject mergestate.PullRequest }

func (s wireTopicSubscribers) Sessions(p mergestate.PullRequest) []string {
	if mergestate.Topic(p) == mergestate.Topic(s.subject) {
		return []string{"s1"}
	}
	return nil
}

func (s wireTopicSubscribers) Subscriptions() ([]mergestate.Subscription, error) {
	subject := s.subject
	subject.TopicOnly = true
	return []mergestate.Subscription{{PullRequest: subject, Sessions: s.Sessions(subject)}}, nil
}

func wirePulls(owner string, count int) []mergestate.PullRequest {
	pulls := make([]mergestate.PullRequest, count)
	for i := range pulls {
		pulls[i] = mergestate.PullRequest{Owner: owner, Repo: "r", Number: strconv.Itoa(i + 1)}
	}
	return pulls
}

type wireRig struct {
	t       *testing.T
	ctx     context.Context
	began   time.Time
	github  *wireGitHub
	client  *githubapp.Client
	bucket  *wireBucket
	reader  *mergestate.Reader
	upFrom  time.Duration
	counted wireCounts
}

func newWireRig(t *testing.T, pem string, pulls ...mergestate.PullRequest) *wireRig {
	t.Helper()
	r := &wireRig{
		t: t, ctx: githubrate.WithCaller(t.Context(), mergeStateCaller), began: time.Now(), github: newWireGitHub(),
		bucket: &wireBucket{values: map[string]wireBucketValue{}}, counted: wireCounts{other: map[string]int{}},
	}
	counter := newDispatchGitHubCounter(io.Discard)
	counter.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state-wire", PEM: pem}, wireAPIBase,
		githubapp.WithHTTPClient(&http.Client{Transport: r.github}), githubapp.WithRateCounter(counter),
		githubapp.WithConditionalReads(githubapp.NewConditionalReads()), githubapp.WithRequestTimeout(mergestate.QueryTimeout))
	if err != nil || client == nil {
		t.Fatalf("build the merge-state App client: %v, %v", client, err)
	}
	r.client = client
	github := appMergeStates{client}
	r.reader = &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) { return r.bucket, nil },
		GitHub: github, Installation: github.Installation, Log: slog.New(slog.DiscardHandler),
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{client})
		},
	}
	for _, p := range pulls {
		value, err := json.Marshal(mergestate.Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.bucket.Create(mergestate.Key(p), value); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *wireRig) at() time.Duration { return time.Since(r.began) }

func (r *wireRig) listener(subscribers mergestate.Subscribers) *mergestate.Listener {
	return &mergestate.Listener{Bucket: r.bucket, Subscribers: subscribers, Publisher: wirePublisher{}, Log: slog.New(slog.DiscardHandler)}
}

func (r *wireRig) runUntil(at time.Duration) {
	stalls := 0
	for r.at() < at {
		next := r.reader.Pass(r.ctx)
		if wait := time.Until(next); wait > 0 {
			time.Sleep(wait)
			stalls = 0
		} else if stalls++; stalls > wireStalls {
			r.t.Fatalf("the reader's passes stayed at %s for %d passes", r.at(), stalls)
		}
		r.reader.ResolveTopics(r.ctx)
	}
}

func (r *wireRig) scansUntil(l *mergestate.Listener, at time.Duration) {
	r.t.Helper()
	for r.at() < at {
		r.runUntil(r.at() + mergestate.ScanInterval)
		if err := l.Scan(); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *wireRig) from(at time.Duration) {
	r.upFrom, r.counted = at, r.github.snapshot()
}

func (r *wireRig) report(path string) {
	r.t.Helper()
	counts := r.github.snapshot().since(r.counted)
	r.t.Logf("WIRE path=%s from=%s until=%s %s", path, r.upFrom, r.at(), counts)
	if counts.total == 0 {
		r.t.Errorf("%s: no request reached the fake GitHub, so this count says nothing", path)
	}
	if unparsed := r.github.unparsedQueries(); unparsed > 0 {
		r.t.Errorf("%s: the fake GitHub could not read %d merge-state queries, so it answered them with no pull request", path, unparsed)
	}
	limit, kept := mergeStateWireMain[path]
	if charged := counts.total - counts.notModified; !kept || counts.total > limit.total || charged > limit.charged {
		r.t.Errorf("%s: %d requests, %d of them charged, want at most main's %d and %d", path, counts.total, charged, limit.total, limit.charged)
	}
}

// The merge-state reader, through the production App client (its token cache, pagination and
// conditional reads) against an in-memory GitHub, sends no more requests than main, in all and
// charged (a 304 is not charged), on each path of TestMergeStateRequestsStayUnderTheCaps. Main's
// counts are from this test at main.
func TestMergeStateRequestsOnTheWire(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	t.Run("control: a lookup past the cache comes back 304 and a repository write is counted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newWireRig(t, pem)
			github := appMergeStates{r.client}
			for range 2 {
				if _, err := github.Installation(r.ctx, "acme", "r"); err != nil {
					t.Fatal(err)
				}
				time.Sleep(11 * time.Minute)
			}
			request, err := http.NewRequest(http.MethodPut, wireAPIBase+"/repos/acme/r/pulls/1/merge", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := r.github.RoundTrip(request)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if got := r.github.snapshot(); got.lookups != 2 || got.notModified != 1 || got.writes != 1 || got.total != 3 {
				t.Errorf("control: two lookups 11 minutes apart and one PUT counted as %s; want 2 lookups, the second a 304, and 1 write", got)
			}
		})
	})
	t.Run("github-failing-1h", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			pulls := wirePulls("acme", 3)
			r := newWireRig(t, pem, pulls...)
			r.github.graphQL = func() (int, string) { return http.StatusBadGateway, "" }
			subscribers := wireSubscribers{}
			for _, p := range pulls {
				subscribers[p] = []string{"s1"}
			}
			r.scansUntil(r.listener(subscribers), time.Hour)
			r.report("github-failing-1h")
		})
	})
	for _, runs := range []time.Duration{30 * time.Minute, 3 * time.Hour} {
		path := fmt.Sprintf("unknown-%s", runs)
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := wirePulls("acme", 1)[0]
				r := newWireRig(t, pem, p)
				r.github.graphQL = func() (int, string) { return http.StatusOK, mergestate.Unknown }
				r.scansUntil(r.listener(wireSubscribers{p: {"s1"}}), runs)
				r.report(path)
			})
		})
	}
	t.Run("uninstalled-topic-2h", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const installed = 2 * time.Hour
			subject := mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
			r := newWireRig(t, pem)
			r.github.setRepositories("acme/other")
			listener := r.listener(wireTopicSubscribers{subject: subject})
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			r.scansUntil(listener, installed)
			r.github.setRepositories("acme/other", "acme/site_io")
			r.scansUntil(listener, installed+mergestate.UnresolvedWait+wireLookLate)
			if r.github.snapshot().graphQL == 0 {
				t.Errorf("the pull request was not read within %s of its installation", mergestate.UnresolvedWait)
			}
			r.report("uninstalled-topic-2h")
		})
	})
	t.Run("uninstalled-pull-2h", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const installed = 2 * time.Hour
			p := wirePulls("acme", 1)[0]
			r := newWireRig(t, pem, p)
			r.github.installed = func(string, string) bool { return r.at() >= installed }
			r.scansUntil(r.listener(wireSubscribers{p: {"s1"}}), installed+mergestate.UnresolvedWait+wireLookLate)
			if r.github.snapshot().graphQL == 0 {
				t.Errorf("the pull request was not read within %s of its installation", mergestate.UnresolvedWait)
			}
			r.report("uninstalled-pull-2h")
		})
	})
	for name, fails := range map[string]bool{"answers": false, "fails": true} {
		path := "down-13h-" + name
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const down = 13 * time.Hour
				pulls := wirePulls("acme", 3)
				r := newWireRig(t, pem, pulls...)
				if fails {
					r.github.graphQL = func() (int, string) { return http.StatusBadGateway, "" }
				}
				subscribers := wireSubscribers{}
				for _, p := range pulls {
					subscribers[p] = []string{"s1"}
				}
				listener := r.listener(subscribers)
				for r.at() < down {
					if err := listener.Scan(); err != nil {
						t.Fatal(err)
					}
					time.Sleep(mergestate.ScanInterval)
				}
				r.from(r.at())
				r.scansUntil(listener, down+time.Hour)
				r.report(path)
			})
		})
	}
}

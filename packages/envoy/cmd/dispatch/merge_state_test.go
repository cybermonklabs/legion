package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
)

type mergeQueryRequest struct {
	authorization string
	query         string
	variables     map[string]string
}

func (q mergeQueryRequest) names(value string) bool {
	return slices.Contains(slices.Collect(maps.Values(q.variables)), value)
}

type mergeStateGitHub struct {
	t             *testing.T
	installations map[string]int64
	pulls         map[string]string

	mu            sync.Mutex
	requests      int
	lists         map[string]int
	queries       []mergeQueryRequest
	refuseQueries int
	refuseLookups int
}

func (g *mergeStateGitHub) refuse(w http.ResponseWriter, status int) {
	if status == http.StatusForbidden {
		w.Header().Set("Retry-After", "60")
	}
	w.WriteHeader(status)
	fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit."}`)
}

func (g *mergeStateGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests++
	if repo, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/installation"); ok {
		id, installed := g.installations[repo]
		switch {
		case g.refuseLookups != 0:
			g.refuse(w, g.refuseLookups)
		case !installed:
			w.WriteHeader(http.StatusNotFound)
		default:
			fmt.Fprintf(w, `{"id":%d,"permissions":{"metadata":"read","pull_requests":"read"}}`, id)
		}
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens"); ok {
		if !slices.ContainsFunc(slices.Collect(maps.Values(g.installations)), func(live int64) bool { return strconv.FormatInt(live, 10) == id }) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_merge_state_%s","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, id, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return
	}
	if r.URL.Path == "/app/installations" || r.URL.Path == "/installation/repositories" {
		g.serveList(w, r)
		return
	}
	if r.URL.Path != "/graphql" {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	var body struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode the GraphQL request: %v", err)
	}
	g.queries = append(g.queries, mergeQueryRequest{authorization: r.Header.Get("Authorization"), query: body.Query, variables: body.Variables})
	if g.refuseQueries != 0 {
		g.refuse(w, g.refuseQueries)
		return
	}
	data := map[string]any{}
	errs := []map[string]any{}
	for _, repository := range mergeQueryRepository.FindAllStringSubmatch(body.Query, -1) {
		alias, name := repository[1], body.Variables[repository[2]]+"/"+body.Variables[repository[3]]
		pulls := map[string]any{}
		for _, number := range mergeQueryPull.FindAllStringSubmatch(repository[4], -1) {
			if pull, ok := g.pulls[name+"#"+number[1]]; ok {
				pulls["p"+number[1]] = json.RawMessage(pull)
			}
		}
		if len(pulls) == 0 {
			data[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "path": []string{alias}, "message": "Could not resolve to a Repository with the name '" + name + "'."})
			continue
		}
		data[alias] = pulls
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data, "errors": errs}); err != nil {
		g.t.Error(err)
	}
}

func (g *mergeStateGitHub) serveList(w http.ResponseWriter, r *http.Request) {
	list, answer := r.URL.Path, any(nil)
	if list == "/app/installations" {
		accounts := map[int64]string{}
		for repo, id := range g.installations {
			accounts[id], _, _ = strings.Cut(repo, "/")
		}
		rows := []map[string]any{}
		for _, id := range slices.Sorted(maps.Keys(accounts)) {
			rows = append(rows, map[string]any{
				"id": id, "account": map[string]string{"login": accounts[id]},
				"permissions": map[string]string{"metadata": "read", "pull_requests": "read"},
			})
		}
		answer = rows
	} else {
		installation := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_merge_state_")
		list += " of " + installation
		rows := []map[string]string{}
		for _, repo := range slices.Sorted(maps.Keys(g.installations)) {
			if strconv.FormatInt(g.installations[repo], 10) == installation {
				rows = append(rows, map[string]string{"full_name": repo})
			}
		}
		answer = map[string]any{"repositories": rows}
	}
	if g.lists == nil {
		g.lists = map[string]int{}
	}
	g.lists[list]++
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		g.t.Error(err)
	}
}

var (
	mergeQueryRepository = regexp.MustCompile(`(r\d+): repository\(owner: \$(o\d+), name: \$(n\d+)\) \{((?: p\d+: pullRequest\(number: \d+\) \{[^}]*\})+) \}`)
	mergeQueryPull       = regexp.MustCompile(`pullRequest\(number: (\d+)\)`)
)

func (g *mergeStateGitHub) sent() (requests int, queries []mergeQueryRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests, slices.Clone(g.queries)
}

func (g *mergeStateGitHub) refuseWith(queries, lookups int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuseQueries, g.refuseLookups = queries, lookups
}

func newMergeStateGitHub(t *testing.T, github *mergeStateGitHub, options ...githubapp.Option) appMergeStates {
	t.Helper()
	github.t = t
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, githubtest.Server(t, githubtest.Spec{Handle: github.serve}), options...)
	if err != nil {
		t.Fatal(err)
	}
	return appMergeStates{client}
}

const conflictingPull = `{"number":%d,"state":"OPEN","headRefOid":"h%d","baseRefName":"main","mergeable":"CONFLICTING"}`

func TestMergeStateQueryReadsEveryRepositoryOfTheBatch(t *testing.T) {
	t.Parallel()
	fake := &mergeStateGitHub{
		installations: map[string]int64{"acme/site.io": 7, "acme/widgets": 7},
		pulls:         map[string]string{"acme/site.io#1": fmt.Sprintf(conflictingPull, 1, 1), "acme/widgets#5": fmt.Sprintf(conflictingPull, 5, 5)},
	}
	github := newMergeStateGitHub(t, fake)
	first := mergestate.PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	missing := mergestate.PullRequest{Owner: "acme", Repo: "site.io", Number: "2147483647"}
	second := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "5"}
	read, err := github.MergeStates(t.Context(), 7, []mergestate.PullRequest{first, missing, second})
	if err != nil {
		t.Fatalf("read three valid pull requests of two repositories: %v", err)
	}
	for p, head := range map[mergestate.PullRequest]string{first: "h1", second: "h5"} {
		if got := read.Answers[p]; got.Err != nil || got.PullRequest != p || got.State != "OPEN" || got.Head != head || got.Base != "main" || got.Mergeable != mergestate.Conflicting {
			t.Errorf("%s#%s = %+v, want it open at %s on main, CONFLICTING", p.Repo, p.Number, got, head)
		}
	}
	if got := read.Answers[missing]; got.Err == nil {
		t.Errorf("the pull request GitHub did not answer = %+v, want its own error", got)
	}
	if !read.Sent || read.Took <= 0 {
		t.Errorf("sent %t, took %s; want a query that was sent and its time", read.Sent, read.Took)
	}
	before, queries := fake.sent()
	if len(queries) != 1 || queries[0].authorization != "Bearer ghs_merge_state_7" {
		t.Fatalf("GraphQL queries = %+v, want one with the installation's token", queries)
	}

	for _, numbers := range [][]string{nil, {"0"}, {"01"}, {"2147483648"}, {"1 }"}} {
		var pulls []mergestate.PullRequest
		for _, n := range numbers {
			pulls = append(pulls, mergestate.PullRequest{Owner: "acme", Repo: "site.io", Number: n})
		}
		if read, err := github.MergeStates(t.Context(), 7, pulls); err == nil || read.Sent {
			t.Errorf("numbers %q were read (%+v), want a refusal before any query", numbers, read)
		}
	}
	if after, _ := fake.sent(); after != before {
		t.Fatalf("invalid numbers sent %d requests to GitHub, want none", after-before)
	}

	fake.refuseWith(http.StatusBadGateway, 0)
	read, err = github.MergeStates(t.Context(), 7, []mergestate.PullRequest{first})
	if err == nil || read.Answers != nil || !read.Sent || !strings.Contains(err.Error(), "status 502") {
		t.Fatalf("a 502 answered %+v, %v; want a sent query, an error naming status 502 and no answer", read, err)
	}
}

type recordedLimits struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (l *recordedLimits) Wait(_ context.Context, scope string) (time.Duration, time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Until(l.until[scope]), time.Now(), nil
}

func (l *recordedLimits) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return l.Wait(ctx, scope)
}

func (l *recordedLimits) Record(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.until[scope] = time.Now().Add(wait)
	return ratelimit.Limit{Scope: scope, Until: l.until[scope], Wait: wait}, nil
}

func (l *recordedLimits) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

func (l *recordedLimits) Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

func TestMergeStateQueryUnderARateLimitNamesItsWait(t *testing.T) {
	t.Parallel()
	pull := mergestate.PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	rig := func(t *testing.T) (*mergeStateGitHub, appMergeStates) {
		fake := &mergeStateGitHub{installations: map[string]int64{"acme/site.io": 7}}
		return fake, newMergeStateGitHub(t, fake, githubapp.WithLimits(&recordedLimits{until: map[string]time.Time{}}))
	}
	t.Run("the query", func(t *testing.T) {
		t.Parallel()
		fake, github := rig(t)
		fake.refuseWith(http.StatusForbidden, 0)
		read, err := github.MergeStates(t.Context(), 7, []mergestate.PullRequest{pull})
		var held *mergestate.HeldError
		if !errors.As(err, &held) || held.Wait != time.Minute || !read.Sent {
			t.Fatalf("a 403 with Retry-After: 60 answered %+v, %v; want a sent query and a wait of 60 s", read, err)
		}
		_, before := fake.sent()
		read, err = github.MergeStates(t.Context(), 7, []mergestate.PullRequest{pull})
		if !errors.As(err, &held) || held.Wait <= 50*time.Second || held.Wait > time.Minute || read.Sent {
			t.Fatalf("a query inside the limit answered %+v, %v; want nothing sent and the rest of the wait", read, err)
		}
		if _, after := fake.sent(); len(after) != len(before) {
			t.Fatalf("GitHub got %d queries, want none inside the limit", len(after)-len(before))
		}
	})
	t.Run("the installation's lookup", func(t *testing.T) {
		t.Parallel()
		fake, github := rig(t)
		fake.refuseWith(0, http.StatusForbidden)
		_, err := github.Installation(t.Context(), pull.Owner, pull.Repo)
		var held *mergestate.HeldError
		if !errors.As(err, &held) || held.Wait != time.Minute || errors.Is(err, mergestate.ErrNoInstalledRepository) {
			t.Fatalf("a 403 with Retry-After: 60 answered %v; want a wait of 60 s", err)
		}
	})
}

type mergeStateRig struct {
	t      *testing.T
	bucket *mergestate.Bound
	reader *mergestate.Reader
	now    time.Time
}

func newMergeStateRig(t *testing.T, github appMergeStates, pulls ...mergestate.PullRequest) *mergeStateRig {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect to NATS: %v", err)
	}
	t.Cleanup(client.Close)
	if err := mergestate.Open(t.Context(), client, 1); err != nil {
		t.Fatalf("open the merge-state bucket: %v", err)
	}
	rig := &mergeStateRig{t: t, now: time.Now(), bucket: &mergestate.Bound{Client: client, Log: slog.New(slog.DiscardHandler)}}
	for _, p := range pulls {
		value, err := json.Marshal(mergestate.Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.bucket.Create(mergestate.Key(p), value); err != nil {
			t.Fatal(err)
		}
	}
	rig.reader = &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) { return rig.bucket, nil },
		GitHub: github, Installation: github.Installation,
		Now: func() time.Time { return rig.now }, Log: slog.New(slog.DiscardHandler),
	}
	return rig
}

func (r *mergeStateRig) record(p mergestate.PullRequest) mergestate.Record {
	r.t.Helper()
	value, _, err := r.bucket.Get(mergestate.Key(p))
	if err != nil {
		r.t.Fatal(err)
	}
	var record mergestate.Record
	if err := json.Unmarshal(value, &record); err != nil {
		r.t.Fatal(err)
	}
	return record
}

func TestMergeStateRepositoryWithoutAnInstallationFailsAlone(t *testing.T) {
	t.Parallel()
	gone := mergestate.PullRequest{Owner: "acme", Repo: "gone", Number: "3"}
	well := mergestate.PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	removed := mergestate.PullRequest{Owner: "acme", Repo: "removed", Number: "4"}
	fake := &mergeStateGitHub{
		installations: map[string]int64{"acme/site.io": 7, "acme/removed": 7},
		pulls:         map[string]string{"acme/site.io#1": fmt.Sprintf(conflictingPull, 1, 1)},
	}
	rig := newMergeStateRig(t, newMergeStateGitHub(t, fake), gone, well, removed)
	rig.reader.Pass(t.Context())
	_, queries := fake.sent()
	if len(queries) != 1 || queries[0].names("gone") || !queries[0].names("site.io") || !queries[0].names("removed") {
		t.Fatalf("queries = %+v, want one that names site.io and removed, and not gone", queries)
	}
	if got := rig.record(well); got.Owed || got.First == nil {
		t.Errorf("site.io #1 = %+v, want it read", got)
	}
	for p, wait := range map[mergestate.PullRequest]time.Duration{gone: mergestate.UnresolvedWait, removed: mergestate.LadderWait} {
		got := rig.record(p)
		if !got.Owed || got.Claim != nil || got.NextReadAt != rig.now.Add(wait).UnixMilli() {
			t.Errorf("%s #%s = %+v, want it owed and due again after %s", p.Repo, p.Number, got, wait)
		}
	}
}

func TestMergeStateMovedRepositoryIsAskedByItsOwnInstallation(t *testing.T) {
	t.Parallel()
	moved := mergestate.PullRequest{Owner: "acme", Repo: "moved", Number: "2"}
	stayed := mergestate.PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	fake := &mergeStateGitHub{
		installations: map[string]int64{"acme/moved": 2, "acme/site.io": 1},
		pulls:         map[string]string{"acme/moved#2": fmt.Sprintf(conflictingPull, 2, 2), "acme/site.io#1": fmt.Sprintf(conflictingPull, 1, 1)},
	}
	rig := newMergeStateRig(t, newMergeStateGitHub(t, fake), moved, stayed)
	for range 2 {
		rig.reader.Pass(t.Context())
	}
	_, queries := fake.sent()
	if len(queries) != 2 {
		t.Fatalf("queries = %+v, want one for each installation", queries)
	}
	for _, query := range queries {
		token, repo := "Bearer ghs_merge_state_1", stayed.Repo
		if query.names(moved.Repo) {
			token, repo = "Bearer ghs_merge_state_2", moved.Repo
		}
		if query.authorization != token || len(query.variables) != 2 || !query.names(repo) {
			t.Errorf("query = %+v, want %s alone with its own installation's token", query, repo)
		}
	}
	for _, p := range []mergestate.PullRequest{moved, stayed} {
		if got := rig.record(p); got.Owed || got.First == nil {
			t.Errorf("%s #%s = %+v, want it read", p.Repo, p.Number, got)
		}
	}
}

type memoryRecords struct {
	values  map[string][]byte
	onWrite func()
}

func (b *memoryRecords) Get(key string) ([]byte, uint64, error) {
	value, kept := b.values[key]
	if !kept {
		return nil, 0, nats.ErrKeyNotFound
	}
	return value, 1, nil
}

func (b *memoryRecords) GetFromLeader(key string) ([]byte, uint64, error) { return b.Get(key) }

func (b *memoryRecords) Create(key string, value []byte) (uint64, error) {
	b.values[key] = value
	return 1, nil
}

func (b *memoryRecords) Update(key string, value []byte, _ uint64) (uint64, error) {
	if onWrite := b.onWrite; onWrite != nil {
		b.onWrite = nil
		onWrite()
	}
	b.values[key] = value
	return 1, nil
}

func (b *memoryRecords) Delete(key string, _ uint64) error {
	delete(b.values, key)
	return nil
}

func (b *memoryRecords) Scan(_ context.Context, filter string, visit func(string, []byte) error) error {
	for key, value := range b.values {
		if !strings.HasPrefix(key, strings.TrimSuffix(filter, ">")) {
			continue
		}
		if err := visit(key, value); err != nil {
			return err
		}
	}
	return nil
}

type answeredHere func(http.ResponseWriter, *http.Request)

func (answer answeredHere) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	answer(w, r)
	return w.Result(), nil
}

type mergeStateQuery struct {
	at    time.Duration
	token string
}

type mergeStateClockRig struct {
	t       *testing.T
	began   time.Time
	fake    *mergeStateGitHub
	records *memoryRecords
	reader  *mergestate.Reader
	queries []mergeStateQuery
	owed    uint64
}

func inMergeStateClock(t *testing.T, fake *mergeStateGitHub, test func(*mergeStateClockRig)) {
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		fake.t = t
		rig := &mergeStateClockRig{t: t, began: time.Now(), fake: fake, records: &memoryRecords{values: map[string][]byte{}}}
		client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, "https://github.test",
			githubapp.WithHTTPClient(&http.Client{Transport: answeredHere(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/graphql" {
					rig.queries = append(rig.queries, mergeStateQuery{rig.at(), r.Header.Get("Authorization")})
				}
				fake.serve(w, r)
			})}))
		if err != nil {
			t.Fatal(err)
		}
		github := appMergeStates{client}
		rig.reader = &mergestate.Reader{
			Bucket: func() (mergestate.Bucket, error) { return rig.records, nil },
			GitHub: github, Installation: github.Installation, Log: slog.New(slog.DiscardHandler),
			NewResolver: (&appRepositoryCatalog{client: client}).resolver,
		}
		test(rig)
	})
}

func (r *mergeStateClockRig) at() time.Duration { return time.Since(r.began) }

func (r *mergeStateClockRig) owe(pulls ...mergestate.PullRequest) {
	r.t.Helper()
	r.owed++
	for _, p := range pulls {
		value, err := json.Marshal(mergestate.Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: r.owed})
		if err != nil {
			r.t.Fatal(err)
		}
		r.records.values[mergestate.Key(p)] = value
	}
}

func (r *mergeStateClockRig) resolves(topic mergestate.PullRequest, repos ...string) {
	r.t.Helper()
	var found []string
	for key, value := range r.records.values {
		var record mergestate.Record
		if err := json.Unmarshal(value, &record); err != nil {
			r.t.Fatalf("decode %s: %v", key, err)
		}
		if !record.TopicOnly && record.Number == topic.Number {
			found = append(found, record.Owner+"/"+record.Repo)
		}
	}
	slices.Sort(found)
	if !slices.Equal(found, repos) {
		r.t.Errorf("at %s the topic %s/%s#%s stands for %q, want %q", r.at(), topic.Owner, topic.Repo, topic.Number, found, repos)
	}
}

func (r *mergeStateClockRig) listed(want map[string]int) {
	r.t.Helper()
	if !maps.Equal(r.fake.lists, want) {
		r.t.Errorf("at %s GitHub was asked for the lists %v, want %v", r.at(), r.fake.lists, want)
	}
}

func TestTheRepositoryListIsReadOnceInTenMinutes(t *testing.T) {
	t.Parallel()
	const every, installed, kept = 30 * time.Second, 5 * time.Minute, 10 * time.Minute
	fake := &mergeStateGitHub{installations: map[string]int64{"acme/site_io": 7}}
	inMergeStateClock(t, fake, func(r *mergeStateClockRig) {
		for r.at() < time.Hour {
			if r.at() == installed {
				fake.installations["acme/site.io"] = 7
			}
			topic := mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: strconv.Itoa(int(r.at()/every) + 1), TopicOnly: true}
			r.owe(topic)
			r.reader.ResolveTopics(r.t.Context())
			if r.at() < kept {
				r.resolves(topic, "acme/site_io")
			} else {
				r.resolves(topic, "acme/site.io", "acme/site_io")
			}
			synctest.Sleep(every)
		}
		r.listed(map[string]int{"/app/installations": 6, "/installation/repositories of 7": 6})
	})
}

// A topic that resolves to nothing from lists that its round did not read itself drops both lists
// and resolves once more in the same round, at most once in ten minutes for the whole catalog.
func TestAnUnknownTopicReadsTheListAgainOnce(t *testing.T) {
	t.Parallel()
	const unknown, most = 10, 12
	fake := &mergeStateGitHub{installations: map[string]int64{"acme/site": 7}}
	inMergeStateClock(t, fake, func(r *mergeStateClockRig) {
		topic := func(owner, repo string, number int) mergestate.PullRequest {
			return mergestate.PullRequest{Owner: owner, Repo: repo, Number: strconv.Itoa(number), TopicOnly: true}
		}
		listed := func(times int) map[string]int {
			return map[string]int{"/app/installations": times, "/installation/repositories of 7": times}
		}
		known, justInstalled := topic("acme", "site", 1), topic("acme", "new", 2)
		for ; r.at() < time.Hour; synctest.Sleep(mergestate.PassInterval) {
			minute, whole := int(r.at()/time.Minute), r.at()%time.Minute == 0
			switch {
			case whole && minute == 0:
				r.owe(known)
			case whole && minute == 1:
				fake.installations["acme/new"] = 7
				r.owe(justInstalled)
			case whole && minute <= 1+unknown:
				r.owe(topic([]string{"acme", "elsewhere"}[minute%2], "unknown", 1+minute))
			}
			r.reader.ResolveTopics(r.t.Context())
			switch {
			case whole && minute == 0:
				r.resolves(known, "acme/site")
				r.listed(listed(1))
			case whole && minute == 1:
				r.resolves(justInstalled, "acme/new")
				r.listed(listed(2))
			case whole && minute == unknown:
				r.listed(listed(2))
			}
		}
		for list, times := range fake.lists {
			if times > most {
				r.t.Errorf("%d unknown topics asked for %s %d times in an hour, want at most %d", unknown, list, times, most)
			}
		}
		r.t.Logf("lists asked for in an hour: %v", fake.lists)
	})
}

func TestMergeStateQueryKeepsThePaceOfItsToken(t *testing.T) {
	t.Parallel()
	const cached = 10 * time.Minute
	moved := mergestate.PullRequest{Owner: "acme", Repo: "moved", Number: "2"}
	other := mergestate.PullRequest{Owner: "other", Repo: "site", Number: "1"}
	fake := &mergeStateGitHub{
		installations: map[string]int64{"acme/moved": 1, "other/site": 2},
		pulls:         map[string]string{"acme/moved#2": fmt.Sprintf(conflictingPull, 2, 2), "other/site#1": fmt.Sprintf(conflictingPull, 1, 1)},
	}
	inMergeStateClock(t, fake, func(r *mergeStateClockRig) {
		pass := func() { synctest.Sleep(time.Until(r.reader.Pass(r.t.Context()))) }
		r.owe(moved)
		pass()
		synctest.Sleep(cached - time.Second - r.at())
		fake.installations["acme/moved"] = 2
		r.owe(moved, other)
		r.records.onWrite = func() { synctest.Sleep(2 * time.Second) }
		for r.at() < cached+time.Minute {
			pass()
		}
		if len(r.queries) != 3 {
			r.t.Errorf("queries %v, want one before the move and one for each repository after it", r.queries)
		}
		for i, query := range r.queries {
			for _, earlier := range r.queries[:i] {
				if gap := query.at - earlier.at; query.token == earlier.token && gap < mergestate.QuerySpacing {
					r.t.Errorf("two queries with %s came %s apart, under %s", query.token, gap, mergestate.QuerySpacing)
				}
			}
		}
	})
}

func TestMergeStateForgetsAnInstallationThatIsGone(t *testing.T) {
	t.Parallel()
	const tokenEnds, cachedAgain, most = time.Hour, 54 * time.Minute, time.Minute
	pull := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "2"}
	fake := &mergeStateGitHub{installations: map[string]int64{"acme/site": 1}, pulls: map[string]string{"acme/site#2": fmt.Sprintf(conflictingPull, 2, 2)}}
	inMergeStateClock(t, fake, func(r *mergeStateClockRig) {
		pass := func() { synctest.Sleep(time.Until(r.reader.Pass(r.t.Context()))) }
		r.owe(pull)
		pass()
		synctest.Sleep(cachedAgain - r.at())
		r.owe(pull)
		pass()
		synctest.Sleep(tokenEnds - r.at())
		fake.installations["acme/site"] = 2
		r.owe(pull)
		for r.at() < tokenEnds+most {
			pass()
		}
		if last := r.queries[len(r.queries)-1]; last.token != "Bearer ghs_merge_state_2" {
			r.t.Errorf("%s after the App was installed anew the last query is %+v, want one of the new installation", most, last)
		}
	})
}

func TestMergeStateCatalogReadsTheAppFreshAndKeepsItsCache(t *testing.T) {
	t.Parallel()
	const installation = `{"id":%d,"account":{"login":%q},"permissions":{"metadata":"read","pull_requests":"read"}}`
	var mu sync.Mutex
	installed := []string{fmt.Sprintf(installation, 7, "acme")}
	repositories := []string{"acme/site_io"}
	installationReads, repositoryReads := 0, 0
	base := githubtest.Server(t, githubtest.Spec{
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /app/installations":
				if r.URL.Query().Get("page") != "1" {
					fmt.Fprint(w, `[]`)
					return
				}
				mu.Lock()
				installationReads++
				fmt.Fprint(w, "["+strings.Join(installed, ",")+"]")
				mu.Unlock()
			case "POST /app/installations/7/access_tokens":
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_catalog","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case "GET /installation/repositories":
				mu.Lock()
				repositoryReads++
				names := slices.Clone(repositories)
				mu.Unlock()
				rows := make([]map[string]string, len(names))
				for i, name := range names {
					rows[i] = map[string]string{"full_name": name}
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"repositories": rows}); err != nil {
					t.Error(err)
				}
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	catalog := &appRepositoryCatalog{client: client}
	reads := func(what string, wantInstallations []mergestate.Installation, wantRepositories []string, wantReads int) {
		t.Helper()
		installations, err := catalog.ReadInstallations(t.Context())
		if err != nil || !slices.Equal(installations, wantInstallations) {
			t.Errorf("%s: the catalog answered installations %+v, %v; want %+v", what, installations, err, wantInstallations)
		}
		names, err := catalog.ReadInstallationRepositoriesByID(t.Context(), 7)
		if err != nil || !slices.Equal(names, wantRepositories) {
			t.Errorf("%s: the catalog answered repositories %v, %v; want %v", what, names, err, wantRepositories)
		}
		mu.Lock()
		defer mu.Unlock()
		if installationReads != wantReads || repositoryReads != wantReads {
			t.Errorf("%s: GitHub was asked for the installations %d times and for the repositories %d times, want %d each", what, installationReads, repositoryReads, wantReads)
		}
	}
	before, repositoriesBefore := []mergestate.Installation{{ID: 7, AccountLogin: "acme"}}, []string{"acme/site_io"}
	after, repositoriesAfter := []mergestate.Installation{{ID: 7, AccountLogin: "acme"}, {ID: 9, AccountLogin: "acme-two"}}, []string{"acme/site_io", "acme/site.io"}

	reads("the first read", before, repositoriesBefore, 1)
	mu.Lock()
	installed = append(installed, fmt.Sprintf(installation, 9, "acme-two"))
	repositories = repositoriesAfter
	mu.Unlock()
	reads("inside the ten minutes", before, repositoriesBefore, 1)
	client.ForgetInstallationLists()
	reads("after the lists were dropped", after, repositoriesAfter, 2)
	reads("after the fresh read", after, repositoriesAfter, 2)
}

func TestMergeStateHoldHasOneHolder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	log := slog.New(slog.DiscardHandler)
	first, second := mergeStateHolder(database.Pool, log), mergeStateHolder(database.Pool, log)
	hold, err := first(t.Context())
	if err != nil || hold == nil {
		t.Fatalf("the first process took %v, %v; want the hold", hold, err)
	}
	if other, err := second(t.Context()); err != nil || other != nil {
		t.Fatalf("the second process took %v, %v while the first holds it; want a nil interface", other, err)
	}
	if err := hold.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	taken, err := second(t.Context())
	if err != nil || taken == nil {
		t.Fatalf("the second process took %v, %v after the release; want the hold", taken, err)
	}
	if err := taken.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMergeStateHoldOutlivesItsHolderByItsTTL(t *testing.T) {
	t.Parallel()
	const ttl = 45 * time.Second
	database := storetest.Open(t)
	dying := storetest.SecondProcess(t, database)
	log := slog.New(slog.DiscardHandler)
	first, second := mergeStateHolder(dying.Pool, log), mergeStateHolder(database.Pool, log)
	hold, err := first(t.Context())
	if err != nil || hold == nil {
		t.Fatalf("the first process took %v, %v; want the hold", hold, err)
	}
	dying.Pool.Close()
	left, held, err := duty.Expiry(t.Context(), database.Pool, mergeStateHold)
	if err != nil || !held || left > ttl {
		t.Fatalf("after its holder died the hold has %s left (held %t, %v), want at most %s", left, held, err, ttl)
	}
	if other, err := second(t.Context()); err != nil || other != nil {
		t.Fatalf("the second process took %v, %v before the hold ran out; want a nil interface", other, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update duty_holds set expires_at = expires_at - make_interval(secs => $1) where name = $2`, ttl.Seconds(), mergeStateHold); err != nil {
		t.Fatal(err)
	}
	taken, err := second(t.Context())
	if err != nil || taken == nil {
		t.Fatalf("the second process took %v, %v once the hold ran out; want the hold", taken, err)
	}
	if err := taken.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

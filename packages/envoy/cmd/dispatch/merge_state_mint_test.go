package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// The columns mergeStateApp counts requests in.
const (
	appMints            = "mints"
	appListings         = "GET /installation/repositories"
	appInstallations    = "GET /app/installations"
	appLookups          = "App-scope installation lookups"
	appQueries          = "POST /graphql"
	appPreEventQueries  = "queries with a token minted before the event"
	appPreEventListings = "listings with a token minted before the event"
)

// mergeStateApp is GitHub for one installation of the App, 7 on acme, over HTTP. Each token it mints
// sees the repositories added to the installation before its mint. A mint is a 201 answer to
// POST /app/installations/7/access_tokens.
type mergeStateApp struct {
	t            *testing.T
	mu           sync.Mutex
	suspended    bool
	installed    []string
	tokens       map[string][]string
	minted       int
	preEvent     int
	unauthorized map[string]bool
	failListings int
	counts       map[string]int
	inside       func()
}

func newMergeStateApp(t *testing.T, installed ...string) (*mergeStateApp, string) {
	app := &mergeStateApp{t: t, installed: installed, tokens: map[string][]string{}, unauthorized: map[string]bool{}, counts: map[string]int{}}
	return app, githubtest.Server(t, githubtest.Spec{Handle: app.handle})
}

func (a *mergeStateApp) change(change func(*mergeStateApp)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(a)
}

// event marks every token minted so far as minted before the event under test, and adds repos.
func (a *mergeStateApp) event(repos ...string) {
	a.change(func(a *mergeStateApp) {
		a.preEvent = a.minted
		a.installed = append(a.installed, repos...)
	})
}

func (a *mergeStateApp) snapshot() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.counts)
}

func (a *mergeStateApp) since(before map[string]int) map[string]int {
	after := a.snapshot()
	for column, n := range before {
		after[column] -= n
	}
	return after
}

var mergeStateAliases = regexp.MustCompile(`p(\d+): pullRequest`)

func (a *mergeStateApp) handle(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	status, body, inside := a.answer(r)
	a.mu.Unlock()
	if inside != nil {
		inside()
	}
	if status == 0 {
		githubtest.Unexpected(a.t, w, r)
		return
	}
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

func (a *mergeStateApp) answer(r *http.Request) (int, string, func()) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	installation := `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`
	if a.suspended {
		installation = fmt.Sprintf(`{"id":7,"account":{"login":"acme"},"suspended_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`,
			time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	}
	rest, ofAcme := strings.CutPrefix(r.URL.Path, "/repos/acme/")
	repo, lookup := strings.CutSuffix(rest, "/installation")
	lookup = lookup && ofAcme
	switch route := r.Method + " " + r.URL.Path; {
	case route == "GET /app/installations":
		if r.URL.Query().Get("page") != "1" {
			return http.StatusOK, `[]`, nil
		}
		a.counts[appInstallations]++
		return http.StatusOK, "[" + installation + "]", nil
	case route == "GET /app/installations/7":
		a.counts[appLookups]++
		return http.StatusOK, installation, nil
	case r.Method == http.MethodGet && lookup:
		a.counts[appLookups]++
		if !slices.Contains(a.installed, repo) {
			return http.StatusNotFound, `{"message":"Not Found"}`, nil
		}
		return http.StatusOK, installation, nil
	case route == "POST /app/installations/7/access_tokens":
		if a.suspended {
			return http.StatusForbidden, `{"message":"This installation has been suspended"}`, nil
		}
		a.minted++
		a.counts[appMints]++
		minted := fmt.Sprintf("ghs_%d", a.minted)
		a.tokens[minted] = slices.Clone(a.installed)
		return http.StatusCreated, fmt.Sprintf(`{"token":%q,"expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`,
			minted, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), nil
	case route == "GET /installation/repositories":
		a.counts[appListings]++
		var minted int
		if _, err := fmt.Sscanf(token, "ghs_%d", &minted); err == nil && minted <= a.preEvent {
			a.counts[appPreEventListings]++
		}
		if a.failListings > 0 {
			a.failListings--
			return http.StatusBadGateway, `{"message":"Server Error"}`, nil
		}
		inside := a.inside
		a.inside = nil
		rows := []map[string]string{}
		for _, name := range a.tokens[token] {
			rows = append(rows, map[string]string{"full_name": "acme/" + name})
		}
		listed, err := json.Marshal(map[string]any{"repositories": rows})
		if err != nil {
			a.t.Error(err)
		}
		return http.StatusOK, string(listed), inside
	case route == "POST /graphql":
		a.counts[appQueries]++
		var minted int
		if _, err := fmt.Sscanf(token, "ghs_%d", &minted); err == nil && minted <= a.preEvent {
			a.counts[appPreEventQueries]++
		}
		if a.unauthorized[token] {
			return http.StatusUnauthorized, `{"message":"Bad credentials"}`, nil
		}
		var query struct {
			Query     string `json:"query"`
			Variables struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			a.t.Error(err)
		}
		if !slices.Contains(a.tokens[token], query.Variables.Name) {
			return http.StatusOK, fmt.Sprintf(`{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name 'acme/%s'."}]}`, query.Variables.Name), nil
		}
		pulls := map[string]any{}
		for _, alias := range mergeStateAliases.FindAllStringSubmatch(query.Query, -1) {
			var number int
			fmt.Sscanf(alias[1], "%d", &number)
			pulls["p"+alias[1]] = map[string]any{"number": number, "state": "OPEN", "headRefOid": "h1", "baseRefName": "main", "mergeable": "MERGEABLE"}
		}
		answered, err := json.Marshal(map[string]any{"data": map[string]any{"repository": pulls}})
		if err != nil {
			a.t.Error(err)
		}
		return http.StatusOK, string(answered), nil
	}
	return 0, "", nil
}

type mergeStateSessions map[mergestate.PullRequest][]string

func (s mergeStateSessions) Sessions(p mergestate.PullRequest) []string { return s[p] }

func (s mergeStateSessions) Subscriptions() ([]mergestate.Subscription, error) {
	var subscriptions []mergestate.Subscription
	for p, sessions := range s {
		subscriptions = append(subscriptions, mergestate.Subscription{PullRequest: p, Sessions: sessions})
	}
	return subscriptions, nil
}

// mergeStateRig is one bucket, a listener, and a Reader with its own App client on base, all on
// one clock that the rig moves.
type mergeStateRig struct {
	t        *testing.T
	base     string
	bucket   *mergeStateMemBucket
	start    time.Time
	now      time.Time
	listener *mergestate.Listener
	reader   *mergestate.Reader
}

func newMergeStateRig(t *testing.T, base string, sessions mergeStateSessions) *mergeStateRig {
	rig := &mergeStateRig{t: t, base: base, bucket: &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}, start: time.Unix(100, 0)}
	rig.now = rig.start
	rig.listener = &mergestate.Listener{Bucket: rig.bucket, Subscribers: sessions, Publisher: mergeStateNoPublisher{}, Log: slog.New(slog.DiscardHandler), Now: rig.clock}
	rig.reader = rig.newReader()
	return rig
}

func (r *mergeStateRig) clock() time.Time { return r.now }

func (r *mergeStateRig) newReader() *mergestate.Reader {
	_, pem := githubtest.Key(r.t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, r.base)
	if err != nil {
		r.t.Fatal(err)
	}
	return &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return r.bucket, nil }, GitHub: newAppMergeStates(client),
		Log: slog.New(slog.DiscardHandler), Now: r.clock,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{client})
		}}
}

// passes runs the reader every PassInterval for d, and the listener's scan every ScanInterval.
func (r *mergeStateRig) passes(d time.Duration) {
	r.t.Helper()
	for end := r.now.Add(d); r.now.Before(end); r.now = r.now.Add(mergestate.PassInterval) {
		if r.now.Sub(r.start)%mergestate.ScanInterval == 0 {
			if err := r.listener.Scan(); err != nil {
				r.t.Fatal(err)
			}
		}
		r.reader.Pass(r.t.Context())
	}
}

func (r *mergeStateRig) observe(event string, body map[string]any) {
	r.t.Helper()
	if err := r.listener.Observe(r.t.Context(), event, body); err != nil {
		r.t.Fatal(err)
	}
}

func (r *mergeStateRig) record(p mergestate.PullRequest) mergestate.Record {
	r.t.Helper()
	value, _, err := r.bucket.Get(mergestate.Key(p))
	if err != nil {
		r.t.Fatalf("the record of %+v: %v", p, err)
	}
	var record mergestate.Record
	if err := json.Unmarshal(value, &record); err != nil {
		r.t.Fatal(err)
	}
	return record
}

func installationEvent(action string) map[string]any {
	return map[string]any{"action": action, "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}}}
}

func repositoriesAdded(repos ...string) map[string]any {
	body := installationEvent("added")
	var added []any
	for _, repo := range repos {
		added = append(added, map[string]any{"name": repo, "full_name": "acme/" + repo})
	}
	body["repositories_added"] = added
	return body
}

// TestMergeStateWakeOfSixPullRequestsMintsOnce: six pull requests of one repository that wait for
// their suspended installation are read within a minute of its unsuspend in two queries, both under
// the one token minted after the event.
func TestMergeStateWakeOfSixPullRequestsMintsOnce(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "site")
	app.change(func(a *mergeStateApp) { a.suspended = true })
	sessions := mergeStateSessions{}
	var pulls []mergestate.PullRequest
	for n := 1; n <= 6; n++ {
		p := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: fmt.Sprint(n)}
		pulls = append(pulls, p)
		sessions[p] = []string{"s" + p.Number}
	}
	rig := newMergeStateRig(t, base, sessions)
	rig.passes(time.Hour)
	if counted := app.snapshot(); counted[appLookups] == 0 || counted[appQueries] != 0 {
		t.Fatalf("UNKNOWN: before the unsuspend the installation was looked up %d times and queried %d times, want the reads refused as suspended", counted[appLookups], counted[appQueries])
	}
	before := app.snapshot()
	app.change(func(a *mergeStateApp) { a.suspended, a.preEvent = false, a.minted })
	rig.observe("installation", installationEvent("unsuspend"))
	rig.passes(time.Minute)
	delta := app.since(before)
	if delta[appMints] != 1 || delta[appQueries] != 2 || delta[appPreEventQueries] != 0 {
		t.Fatalf("within a minute of the unsuspend: mints %d, queries %d, queries with a token minted before it %d; want 1, 2, 0", delta[appMints], delta[appQueries], delta[appPreEventQueries])
	}
	for _, p := range pulls {
		if rig.record(p).Owed {
			t.Errorf("#%s is still owed a read", p.Number)
		}
	}
}

// TestMergeStateWakeOfATopicAndAPullRequestMintsAndListsOnce: an `added` event that names a topic's
// repository and the repository of a waiting pull request costs one mint and one listing.
func TestMergeStateWakeOfATopicAndAPullRequestMintsAndListsOnce(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "other")
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "5", TopicOnly: true}
	site := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	rig := newMergeStateRig(t, base, mergeStateSessions{topic: {"s1"}, site: {"s2"}})
	rig.passes(time.Hour)
	if counted := app.snapshot(); counted[appListings] != 1 || counted[appQueries] != 0 {
		t.Fatalf("UNKNOWN: before the event the installation was listed %d times and queried %d times, want 1 and 0", counted[appListings], counted[appQueries])
	}
	before := app.snapshot()
	app.event("newrepo", "site")
	rig.observe("installation_repositories", repositoriesAdded("newrepo", "site"))
	rig.passes(time.Minute)
	delta := app.since(before)
	if delta[appMints] != 1 || delta[appListings] != 1 || delta[appPreEventQueries] != 0 {
		t.Fatalf("within a minute of the added event: mints %d, listings %d, queries with a token minted before it %d; want 1, 1, 0", delta[appMints], delta[appListings], delta[appPreEventQueries])
	}
	if !rig.record(topic).Resolved || rig.record(site).Owed {
		t.Fatalf("after the added event the topic is resolved %t and the pull request owed %t, want resolved and read", rig.record(topic).Resolved, rig.record(site).Owed)
	}
}

// TestMergeStateTwoReadersResolveAWokenTopicOnce: a second Dispatch process whose pass runs while
// the first lists a woken topic's installation neither lists nor mints for that topic.
func TestMergeStateTwoReadersResolveAWokenTopicOnce(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "other")
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "5", TopicOnly: true}
	rig := newMergeStateRig(t, base, mergeStateSessions{topic: {"s1"}})
	rig.passes(time.Hour)
	second := rig.newReader()
	var ran atomic.Bool
	before := app.snapshot()
	app.event("newrepo")
	app.change(func(a *mergeStateApp) {
		a.inside = func() {
			second.Pass(context.Background())
			ran.Store(true)
		}
	})
	rig.observe("installation_repositories", repositoriesAdded("newrepo"))
	rig.reader.Pass(t.Context())
	if !ran.Load() {
		t.Fatal("UNKNOWN: the first reader made no listing, so the second reader's pass never ran inside one")
	}
	if delta := app.since(before); delta[appListings] != 1 || delta[appMints] != 1 {
		t.Fatalf("two readers on one woken topic made %d listings and %d mints, want 1 and 1", delta[appListings], delta[appMints])
	}
}

// TestMergeStateOnePassListsAnInstallationOnce: a pass that resolves a topic woken by an `added`
// event and a topic owed a read for another cause, which sorts first, lists the installation once.
func TestMergeStateOnePassListsAnInstallationOnce(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "other")
	a := mergestate.PullRequest{Owner: "acme", Repo: "a", Number: "1", TopicOnly: true}
	b := mergestate.PullRequest{Owner: "acme", Repo: "b", Number: "1", TopicOnly: true}
	sessions := mergeStateSessions{a: {"s1"}, b: {"s2"}}
	rig := newMergeStateRig(t, base, sessions)
	rig.passes(time.Hour)
	sessions[a] = []string{"s1", "s3"}
	if err := rig.listener.Scan(); err != nil {
		t.Fatal(err)
	}
	app.event("b")
	rig.observe("installation_repositories", repositoriesAdded("b"))
	if !rig.record(a).Due(rig.now) || !rig.record(b).Due(rig.now) {
		t.Fatalf("UNKNOWN: before the pass topic a is due %t and topic b due %t, want both", rig.record(a).Due(rig.now), rig.record(b).Due(rig.now))
	}
	before := app.snapshot()
	rig.reader.Pass(t.Context())
	if delta := app.since(before); delta[appListings] != 1 {
		t.Fatalf("one pass over two due topics of one installation listed it %d times, want 1", delta[appListings])
	}
	if !rig.record(b).Resolved {
		t.Fatal("the topic the added event named did not resolve")
	}
}

// TestMergeStateUnauthorizedPostEventTokenIsMintedAgain: a query GitHub answers 401 with the token
// minted after an unsuspend drops that token, and the next try mints again and reads: a refused
// token costs one more mint, bounded by the retry budget.
func TestMergeStateUnauthorizedPostEventTokenIsMintedAgain(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "site")
	app.change(func(a *mergeStateApp) { a.suspended = true })
	p := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	rig := newMergeStateRig(t, base, mergeStateSessions{p: {"s1"}})
	rig.passes(time.Hour)
	before := app.snapshot()
	app.change(func(a *mergeStateApp) {
		a.suspended = false
		a.unauthorized[fmt.Sprintf("ghs_%d", a.minted+1)] = true
	})
	rig.observe("installation", installationEvent("unsuspend"))
	rig.passes(time.Minute)
	delta := app.since(before)
	if delta[appMints] != 2 || delta[appQueries] != 2 || rig.record(p).Owed {
		t.Fatalf("within a minute of the unsuspend, with its first token refused: mints %d, queries %d, owed %t; want 2, 2 and the read applied", delta[appMints], delta[appQueries], rig.record(p).Owed)
	}
}

// mainResolverListings is the installation listings main 9d3ea867 makes in the six hours of
// TestMergeStateResolverRESTOverSixHours: a listing for the three topics at every UnresolvedWait.
const mainResolverListings = 37

// TestMergeStateResolverRESTOverSixHours: three topics on acme that no repository of its installation
// matches wait six hours, through an `added` event for another repository at one hour and one for
// the first topic's repository at three hours. The installation's repository listings over those
// six hours stay at or below main's count for the same six hours. The App's installation lists and
// its lookups of one repository's installation are App-scope calls, counted apart.
func TestMergeStateResolverRESTOverSixHours(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "other")
	sessions := mergeStateSessions{}
	for i, repo := range []string{"one", "two", "three"} {
		sessions[mergestate.PullRequest{Owner: "acme", Repo: repo, Number: "1", TopicOnly: true}] = []string{fmt.Sprintf("s%d", i+1)}
	}
	rig := newMergeStateRig(t, base, sessions)
	rig.passes(time.Hour)
	app.event("unrelated")
	rig.observe("installation_repositories", repositoriesAdded("unrelated"))
	rig.passes(2 * time.Hour)
	app.event("one")
	rig.observe("installation_repositories", repositoriesAdded("one"))
	rig.passes(3*time.Hour + mergestate.PassInterval)
	counted := app.snapshot()
	t.Logf("six hours: %s %d, %s %d, %s %d, %s %d, %s %d", appListings, counted[appListings], appInstallations, counted[appInstallations],
		appLookups, counted[appLookups], appMints, counted[appMints], appQueries, counted[appQueries])
	if counted[appListings] == 0 {
		t.Fatal("UNKNOWN: the topics were never listed")
	}
	if counted[appListings] > mainResolverListings {
		t.Fatalf("six hours listed the installation's repositories %d times, want at most main's %d", counted[appListings], mainResolverListings)
	}
}

// TestMergeStateRetryInAnotherProcessListsWithATokenMintedAfterTheEvent: a topic's listing after an
// `added` event that GitHub fails after the mint, in one Dispatch process, is retried by another
// process whose installation token predates the event; that retry lists with a token minted after
// the event, so the topic resolves.
func TestMergeStateRetryInAnotherProcessListsWithATokenMintedAfterTheEvent(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "other")
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "5", TopicOnly: true}
	rig := newMergeStateRig(t, base, mergeStateSessions{topic: {"s1"}})
	first, second := rig.reader, rig.newReader()
	step := func(reader *mergestate.Reader) {
		if rig.now.Sub(rig.start)%mergestate.ScanInterval == 0 {
			if err := rig.listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
		reader.Pass(t.Context())
		rig.now = rig.now.Add(mergestate.PassInterval)
	}
	step(second)
	if counted := app.snapshot(); counted[appMints] != 1 || counted[appListings] != 1 {
		t.Fatalf("UNKNOWN: the second process's first pass minted %d times and listed %d times, want 1 and 1 so it caches a token", counted[appMints], counted[appListings])
	}
	for rig.now.Sub(rig.start) < time.Hour {
		step(second)
	}
	app.event("newrepo")
	app.change(func(a *mergeStateApp) { a.failListings = 100 })
	rig.observe("installation_repositories", repositoriesAdded("newrepo"))
	before := app.snapshot()
	step(first)
	app.change(func(a *mergeStateApp) { a.failListings = 0 })
	if delta := app.since(before); delta[appMints] != 1 || delta[appListings] == 0 || rig.record(topic).Resolved {
		t.Fatalf("UNKNOWN: the first process's pass after the event minted %d times and listed %d times, resolved %t; want 1 mint and failed listings",
			delta[appMints], delta[appListings], rig.record(topic).Resolved)
	}
	for range time.Minute / mergestate.PassInterval {
		step(second)
	}
	delta := app.since(before)
	if delta[appPreEventListings] != 0 || !rig.record(topic).Resolved {
		t.Fatalf("within a minute the second process listed with a token minted before the event %d times, and the topic is resolved %t; want 0 and resolved",
			delta[appPreEventListings], rig.record(topic).Resolved)
	}
}

// TestMergeStateCanonicalRecordAResolutionWritesIsReadWithATokenMintedAfterTheEvent: a pull request
// record that one Dispatch process's fresh resolution of a woken topic writes is read by another
// process whose installation token predates the `added` event; that read uses a token minted after
// the event.
func TestMergeStateCanonicalRecordAResolutionWritesIsReadWithATokenMintedAfterTheEvent(t *testing.T) {
	t.Parallel()
	app, base := newMergeStateApp(t, "other")
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "5", TopicOnly: true}
	canonical := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "5"}
	rig := newMergeStateRig(t, base, mergeStateSessions{topic: {"s1"}})
	first, second := rig.reader, rig.newReader()
	step := func(reader *mergestate.Reader) {
		if rig.now.Sub(rig.start)%mergestate.ScanInterval == 0 {
			if err := rig.listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
		reader.Pass(t.Context())
		rig.now = rig.now.Add(mergestate.PassInterval)
	}
	for rig.now.Sub(rig.start) < time.Hour {
		step(second)
	}
	if counted := app.snapshot(); counted[appMints] != 1 || counted[appListings] != 1 {
		t.Fatalf("UNKNOWN: the second process's first hour minted %d times and listed %d times, want 1 and 1 so it caches a token", counted[appMints], counted[appListings])
	}
	app.event("newrepo")
	rig.observe("installation_repositories", repositoriesAdded("newrepo"))
	step(first)
	if _, _, err := rig.bucket.Get(mergestate.Key(canonical)); err != nil || !rig.record(topic).Resolved {
		t.Fatalf("UNKNOWN: the first process's pass after the event resolved the topic %t and wrote the pull request's record (error %v); want both",
			rig.record(topic).Resolved, err)
	}
	before := app.snapshot()
	for range time.Minute / mergestate.PassInterval {
		step(second)
	}
	delta := app.since(before)
	if delta[appQueries] == 0 {
		t.Fatal("UNKNOWN: the second process never read the pull request")
	}
	if delta[appPreEventQueries] != 0 || rig.record(canonical).Owed {
		t.Fatalf("within a minute the second process queried with a token minted before the event %d times, and the pull request is owed %t; want 0 and read",
			delta[appPreEventQueries], rig.record(canonical).Owed)
	}
}

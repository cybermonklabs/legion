package daemon

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type rateInstallation struct {
	id, owner, repository             string
	refused                           bool
	refusalBody                       string
	coreAhead                         time.Duration
	listing, workflows                int
	workflowsUsed                     int
	listingBody                       string
	bareWorkflows, secondaryWorkflows bool
	rateLimit                         int
	noGraphQL                         bool
	graphQLUsed                       int
	graphQLAhead                      time.Duration
	pullsAhead                        time.Duration
	pullsUsed                         int
	permissions                       map[string]string
	suspended                         bool
}

func listedPermissions(installation rateInstallation) map[string]string {
	if installation.permissions != nil {
		return installation.permissions
	}
	return map[string]string{"contents": "read", "metadata": "read"}
}

const readingLimit = 5000

func coreUsed(id string) int {
	n, _ := strconv.Atoi(id)
	return 10 * n
}

func graphQLUsed(id string) int {
	n, _ := strconv.Atoi(id)
	return n
}

var rateSlugs = map[string]string{"1": "example-implement", "2": "example-review"}

type rateGitHub struct {
	url, key            string
	start, graphQLReset time.Time

	mu          sync.Mutex
	listed      map[string][]rateInstallation
	listStatus  int
	byID        map[string]rateInstallation
	tokens      map[string]string
	calls       map[string]int
	onRateLimit func()
}

func rateStandIn(t *testing.T, installations ...rateInstallation) *rateGitHub {
	t.Helper()
	return rateStandInFor(t, map[string][]rateInstallation{"1": installations})
}

func rateStandInFor(t *testing.T, listed map[string][]rateInstallation) *rateGitHub {
	t.Helper()
	return rateStandInWithAnswer(t, listed, nil)
}

func rateStandInWithAnswer(t *testing.T, listed map[string][]rateInstallation, answer func(http.ResponseWriter, *http.Request, rateInstallation, time.Time) bool) *rateGitHub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	github := &rateGitHub{
		key:          string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		start:        now,
		graphQLReset: now.Add(30 * time.Minute),
		listed:       map[string][]rateInstallation{},
		byID:         map[string]rateInstallation{},
		tokens:       map[string]string{},
		calls:        map[string]int{},
	}
	for app, installations := range listed {
		github.list(app, installations...)
	}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app":
			slug, known := rateSlugs[jwtIssuer(t, r)]
			if !known {
				githubtest.Unexpected(t, w, r)
				return
			}
			fmt.Fprintf(w, `{"slug":%q}`, slug)
		case r.URL.Path == "/app/installations":
			app := jwtIssuer(t, r)
			github.mu.Lock()
			installations, known := github.listed[app]
			status := github.listStatus
			github.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				fmt.Fprint(w, `{"message":"Server Error"}`)
				return
			}
			if !known {
				githubtest.Unexpected(t, w, r)
				return
			}
			entries := make([]string, 0, len(installations))
			for _, installation := range installations {
				permissions, _ := json.Marshal(listedPermissions(installation))
				since := "null"
				if installation.suspended {
					since = `"2026-11-14T08:00:00Z"`
				}
				entries = append(entries, fmt.Sprintf(`{"id":%s,"app_slug":%q,"account":{"login":%q},"permissions":%s,"suspended_at":%s}`,
					installation.id, rateSlugs[app], installation.owner, permissions, since))
			}
			fmt.Fprintf(w, "[%s]", strings.Join(entries, ","))
		case strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			owner, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
			github.mu.Lock()
			installations := github.listed[jwtIssuer(t, r)]
			github.mu.Unlock()
			for _, installation := range installations {
				if installation.owner == owner {
					fmt.Fprintf(w, `{"id":%s}`, installation.id)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			github.mu.Lock()
			installation, known := github.byID[id]
			github.mu.Unlock()
			if !known {
				githubtest.Unexpected(t, w, r)
				return
			}
			if installation.refused {
				w.WriteHeader(http.StatusForbidden)
				if installation.refusalBody != "" {
					fmt.Fprint(w, installation.refusalBody)
					return
				}
				fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
				return
			}
			github.mu.Lock()
			token := fmt.Sprintf("rate-reading-%s-%d", id, len(github.tokens)+1)
			github.tokens[token] = id
			github.mu.Unlock()
			mintedToken(w, token, exchangeBody(t, r))
		case strings.HasPrefix(r.URL.Path, "/app/installations/"):
			id := strings.TrimPrefix(r.URL.Path, "/app/installations/")
			fmt.Fprintf(w, `{"id":%s,"permissions":{"actions":"write","attestations":"read","checks":"write","contents":"write","issues":"write","metadata":"read","pull_requests":"write","security_events":"write","statuses":"write","workflows":"write"},"suspended_at":null}`, id)
		default:
			installation, ok := github.installationOf(r)
			if !ok {
				githubtest.Unexpected(t, w, r)
				return
			}
			if answer == nil || !answer(w, r, installation, github.coreReset(installation)) {
				github.answer(t, w, r, installation)
			}
		}
	}})
	return github
}

func (g *rateGitHub) list(app string, installations ...rateInstallation) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed[app] = installations
	for _, installation := range installations {
		g.byID[installation.id] = installation
	}
}

func (g *rateGitHub) refuseLists(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listStatus = status
}

func (g *rateGitHub) whenRateLimitIsRead(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onRateLimit = f
}

func (g *rateGitHub) callsTo(installation, path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[installation+" "+path]
}

func (g *rateGitHub) coreReset(installation rateInstallation) time.Time {
	if installation.coreAhead == 0 {
		return g.start.Add(5 * time.Minute)
	}
	return g.start.Add(installation.coreAhead)
}

func (g *rateGitHub) installationOf(r *http.Request) (rateInstallation, bool) {
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	g.mu.Lock()
	defer g.mu.Unlock()
	id, ok := g.tokens[token]
	return g.byID[id], ok
}

func (g *rateGitHub) answer(t *testing.T, w http.ResponseWriter, r *http.Request, installation rateInstallation) {
	t.Helper()
	g.mu.Lock()
	g.calls[installation.id+" "+r.URL.Path]++
	onRateLimit := g.onRateLimit
	g.mu.Unlock()
	reset := g.coreReset(installation)
	switch r.URL.Path {
	case "/rate_limit":
		if onRateLimit != nil {
			onRateLimit()
		}
		if installation.rateLimit != 0 {
			w.WriteHeader(installation.rateLimit)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			return
		}
		used, graphQLReset := graphQLUsed(installation.id), g.graphQLReset
		if installation.graphQLUsed != 0 {
			used = installation.graphQLUsed
		}
		if installation.graphQLAhead != 0 {
			graphQLReset = g.start.Add(installation.graphQLAhead)
		}
		graphQL := fmt.Sprintf(`,"graphql":{"limit":%d,"used":%d,"remaining":%d,"reset":%d}`,
			readingLimit, used, readingLimit-used, graphQLReset.Unix())
		if installation.noGraphQL {
			graphQL = ""
		}
		fmt.Fprintf(w, `{"resources":{"core":{"limit":%d,"used":0,"remaining":%d,"reset":%d}%s}}`, readingLimit, readingLimit, reset.Unix(), graphQL)
		return
	case "/graphql":
		counterHeaders(w, githubrate.GraphQL, graphQLUsed(installation.id), g.graphQLReset)
		fmt.Fprint(w, `{"data":{"viewer":{"login":"example-implement[bot]"}}}`)
		return
	}
	repository := "/repos/" + installation.repository
	switch r.URL.Path {
	case "/installation/repositories":
		if installation.listing != 0 {
			spentRefusal(w, installation.listing, reset)
			return
		}
		counterHeaders(w, githubrate.Core, coreUsed(installation.id), reset)
		if installation.listingBody != "" {
			fmt.Fprint(w, installation.listingBody)
			return
		}
		fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, installation.repository)
	case repository + "/actions/workflows":
		switch {
		case installation.bareWorkflows:
			fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
		case installation.secondaryWorkflows:
			w.Header().Set("Retry-After", "3600")
			w.Header().Set("X-RateLimit-Remaining", "4000")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
		case installation.workflows != 0:
			spentRefusal(w, installation.workflows, reset)
		default:
			used := coreUsed(installation.id)
			if installation.workflowsUsed != 0 {
				used = installation.workflowsUsed
			}
			counterHeaders(w, githubrate.Core, used, reset)
			fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
		}
	case "/users/example-implement[bot]", "/users/example-review[bot]":
		counterHeaders(w, githubrate.Core, coreUsed(installation.id), reset)
		fmt.Fprint(w, `{"id":42}`)
	case repository:
		counterHeaders(w, githubrate.Core, coreUsed(installation.id), reset)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, installation.repository)
	case repository + "/pulls/1":
		if installation.pullsAhead != 0 {
			counterHeaders(w, githubrate.Core, installation.pullsUsed, g.start.Add(installation.pullsAhead))
		} else {
			counterHeaders(w, githubrate.Core, coreUsed(installation.id), reset)
		}
		fmt.Fprint(w, `{"number":1}`)
	default:
		githubtest.Unexpected(t, w, r)
	}
}

func counterHeaders(w http.ResponseWriter, counter string, used int, reset time.Time) {
	w.Header().Set("X-RateLimit-Resource", counter)
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(readingLimit))
	w.Header().Set("X-RateLimit-Used", strconv.Itoa(used))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(readingLimit-used))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
}

func spentRefusal(w http.ResponseWriter, status int, reset time.Time) {
	counterHeaders(w, githubrate.Core, readingLimit, reset)
	w.WriteHeader(status)
	fmt.Fprint(w, `{"message":"API rate limit exceeded for installation."}`)
}

func rateTokens(t *testing.T, github *rateGitHub, apps config.GitHubApps) (*appauth.Manager, *githubrate.Counter) {
	t.Helper()
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	tokens, counter := countingTokens(apps, github.url, nil, quietLogger())
	t.Cleanup(tokens.Close)
	return tokens, counter
}

type rateClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *rateClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *rateClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

type rateRig struct {
	github  *rateGitHub
	tokens  *appauth.Manager
	counter *githubrate.Counter
	reader  *rateReader
	logs    *testlog.Buffer
	clock   *rateClock
}

func newRateRig(t *testing.T, github *rateGitHub, apps config.GitHubApps) *rateRig {
	t.Helper()
	tokens, counter := rateTokens(t, github, apps)
	logs := &testlog.Buffer{}
	clock := &rateClock{at: github.start}
	reader := newRateReader(tokens, counter, apps, "ACME", github.url, slog.New(slog.NewJSONHandler(logs, nil)))
	reader.now = clock.now
	return &rateRig{github: github, tokens: tokens, counter: counter, reader: reader, logs: logs, clock: clock}
}

func (r *rateRig) passes(t *testing.T, n int, between func(next int)) ([]time.Time, [][]rateLine) {
	t.Helper()
	var dues []time.Time
	var ends []int
	done := make(chan struct{})
	r.reader.after = func(wait time.Duration) <-chan time.Time {
		ends = append(ends, r.logs.Len())
		dues = append(dues, r.clock.now().Add(wait))
		fired := make(chan time.Time, 1)
		if len(ends) == n {
			close(done)
			return fired
		}
		r.clock.set(dues[len(dues)-1])
		if between != nil {
			between(len(ends) + 1)
		}
		fired <- r.clock.now()
		return fired
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		r.reader.run(ctx)
	}()
	closed := func(c chan struct{}) func() bool {
		return func() bool {
			select {
			case <-c:
				return true
			default:
				return false
			}
		}
	}
	testwait.Eventually(t, "the rate reading's last pass", closed(done))
	cancel()
	testwait.Eventually(t, "the rate reading to stop", closed(stopped))
	logs := r.logs.String()
	passes := make([][]rateLine, 0, n)
	for start, end := 0, 0; len(passes) < n; start = end {
		end = ends[len(passes)]
		passes = append(passes, rateLines(t, logs[start:end]))
	}
	return dues, passes
}

type rateLine struct {
	Msg            string            `json:"msg"`
	Program        string            `json:"program"`
	Process        string            `json:"process"`
	Project        string            `json:"project"`
	AppID          string            `json:"app_id"`
	AppSlug        string            `json:"app_slug"`
	Owner          string            `json:"owner"`
	InstallationID string            `json:"installation_id"`
	Installations  int               `json:"installations"`
	Permissions    map[string]string `json:"permissions"`
	BeforeReset    bool              `json:"before_reset"`
	Error          string            `json:"error"`
	CoreUsed       *int              `json:"core_used"`
	CoreLimit      *int              `json:"core_limit"`
	CoreReset      string            `json:"core_reset"`
	CoreOwn        map[string]int    `json:"core_own"`
	GraphQLUsed    *int              `json:"graphql_used"`
	GraphQLLimit   *int              `json:"graphql_limit"`
	GraphQLReset   string            `json:"graphql_reset"`
	GraphQLOwn     map[string]int    `json:"graphql_own"`
	CoreWindows    []rateWindow      `json:"core_windows"`
	GraphQLWindows []rateWindow      `json:"graphql_windows"`
	PointsOwn      map[string]int    `json:"graphql_points_own"`
	PointsBound    map[string]int    `json:"graphql_points_bound"`
}

type rateWindow struct {
	Used  int            `json:"used"`
	Limit int            `json:"limit"`
	Reset string         `json:"reset"`
	Own   map[string]int `json:"own"`
}

func rateLines(t *testing.T, logs string) []rateLine {
	t.Helper()
	var readings []rateLine
	for _, text := range strings.Split(strings.TrimSpace(logs), "\n") {
		if text == "" {
			continue
		}
		var line rateLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("the log line %q is not one JSON object: %v", text, err)
		}
		if line.Msg == githubrate.Msg {
			readings = append(readings, line)
		}
	}
	return readings
}

func lineIDs(lines []rateLine) []string {
	ids := make([]string, 0, len(lines))
	for _, line := range lines {
		ids = append(ids, line.InstallationID)
	}
	return ids
}

func checkDueAt(t *testing.T, what string, due, want time.Time) {
	t.Helper()
	if !due.Equal(want) {
		t.Errorf("%s was due at %s, want %s", what, due.Format(time.RFC3339Nano), want.Format(time.RFC3339))
	}
}

func checkReadLine(t *testing.T, github *rateGitHub, line rateLine, installation rateInstallation) {
	t.Helper()
	if line.Error != "" {
		t.Errorf("installation %s's line carries error %q, want its counters", installation.id, line.Error)
		return
	}
	for _, field := range []struct {
		name      string
		got       *int
		want      int
		gotReset  string
		wantReset time.Time
	}{
		{"core_used", line.CoreUsed, coreUsed(installation.id), line.CoreReset, github.coreReset(installation)},
		{"core_limit", line.CoreLimit, readingLimit, line.CoreReset, github.coreReset(installation)},
		{"graphql_used", line.GraphQLUsed, graphQLUsed(installation.id), line.GraphQLReset, github.graphQLReset},
		{"graphql_limit", line.GraphQLLimit, readingLimit, line.GraphQLReset, github.graphQLReset},
	} {
		if field.got == nil || *field.got != field.want {
			t.Errorf("installation %s's %s = %v, want %d", installation.id, field.name, field.got, field.want)
		}
		if want := field.wantReset.UTC().Format(time.RFC3339); field.gotReset != want {
			t.Errorf("installation %s's reset beside %s = %q, want %q", installation.id, field.name, field.gotReset, want)
		}
	}
}

func checkErrorLine(t *testing.T, line rateLine, want string) {
	t.Helper()
	checkErrorLineAt(t, line, want, false)
}

func checkErrorLineAt(t *testing.T, line rateLine, want string, beforeReset bool) {
	t.Helper()
	if !strings.Contains(line.Error, want) || line.BeforeReset != beforeReset {
		t.Errorf("installation %s's line = %+v, want an error naming %q and before_reset %t", line.InstallationID, line, want, beforeReset)
	}
	if line.CoreUsed != nil || line.GraphQLUsed != nil || line.CoreOwn != nil || line.GraphQLOwn != nil || line.PointsOwn != nil || line.PointsBound != nil {
		t.Errorf("installation %s's failed line = %+v, want no counter", line.InstallationID, line)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingIsOneJSONLine(t *testing.T) {
	installations := []rateInstallation{
		{id: "77", owner: "acme", repository: "acme/widgets", permissions: map[string]string{"contents": "write", "metadata": "read"}},
		{id: "78", owner: "initech", repository: "initech/gadgets", permissions: map[string]string{"metadata": "read"}},
		{id: "79", owner: "globex", repository: "globex/gizmos", permissions: map[string]string{"issues": "read", "metadata": "read"}},
	}
	github := rateStandIn(t, installations...)
	apps := config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", TokenCommand: "exit 1"},
	}
	rig := newRateRig(t, github, apps)

	outbox := githubrate.WithCaller(context.Background(), "outbox")
	lease, err := rig.tokens.Token(outbox, appauth.Implement, "acme")
	if err != nil {
		t.Fatalf("mint acme's write token: %v", err)
	}
	if lease.Installation != "77" {
		t.Errorf("acme's lease names installation %q, want 77", lease.Installation)
	}
	if err := (githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(github.url, ghrepo.MustParse("acme/widgets"))}).Get(outbox, "/pulls/1", nil); err != nil {
		t.Fatalf("read acme/widgets#1: %v", err)
	}
	query, err := http.NewRequestWithContext(outbox, http.MethodPost, github.url+"/graphql", strings.NewReader(`{"query":"{viewer{login}}"}`))
	if err != nil {
		t.Fatal(err)
	}
	query.Header.Set("Authorization", "Bearer "+lease.Token)
	answered, err := githubrest.HTTPClient().Do(query)
	if err != nil {
		t.Fatalf("query GitHub's GraphQL API: %v", err)
	}
	answered.Body.Close()

	dues, passes := rig.passes(t, 2, nil)

	checkDueAt(t, "the second pass", dues[0], github.coreReset(installations[0]).Add(-githubrate.BeforeReset))
	if keyless := strings.Count(rig.logs.String(), rateReadingKeyless); keyless != 1 {
		t.Errorf("the log says %d times that the review App holds no key, want once:\n%s", keyless, rig.logs.String())
	}
	if started := strings.Count(rig.logs.String(), rateReadingStarts); started != 1 {
		t.Errorf("the log says %d times that the reading starts, want once:\n%s", started, rig.logs.String())
	}
	if !strings.Contains(rig.logs.String(), `"interval":"10m0s"`) {
		t.Errorf("the start line does not give the interval as \"10m0s\":\n%s", rig.logs.String())
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for pass, lines := range passes {
		if len(lines) != len(installations) {
			t.Fatalf("pass %d wrote %d lines, want one for each of the %d installations listed", pass+1, len(lines), len(installations))
		}
		read := map[string]bool{}
		for _, line := range lines {
			var installation rateInstallation
			for _, listed := range installations {
				if listed.id == line.InstallationID {
					installation = listed
				}
			}
			if installation.id == "" || read[installation.id] {
				t.Errorf("pass %d wrote a line for installation %q, want one line for each of 77, 78 and 79", pass+1, line.InstallationID)
				continue
			}
			read[installation.id] = true
			if line.Program != "daemon" || line.Process != hostname || line.Project != "ACME" || line.AppID != "1" || line.AppSlug != "example-implement" ||
				line.Owner != installation.owner || line.Installations != len(installations) || line.BeforeReset != (pass == 1) {
				t.Errorf("pass %d's line for installation %s = %+v, want program daemon, process %s, project ACME, App 1 example-implement, owner %s, installations %d and before_reset %t",
					pass+1, installation.id, line, hostname, installation.owner, len(installations), pass == 1)
			}
			checkReadLine(t, github, line, installation)
			if !maps.Equal(line.Permissions, installation.permissions) {
				t.Errorf("pass %d's line for installation %s says permissions %v, want the list's %v", pass+1, installation.id, line.Permissions, installation.permissions)
			}
			wantCore, wantGraphQL := map[string]int{"rate_reading": 2 + pass}, map[string]int{}
			wantBound := map[string]int{}
			if installation.id == "77" {
				wantCore["outbox"], wantGraphQL["outbox"], wantBound["outbox"] = 2, 1, graphQLUsed("77")
			}
			if !maps.Equal(line.CoreOwn, wantCore) || line.CoreOwn == nil {
				t.Errorf("pass %d's core_own of installation %s = %v, want %v", pass+1, installation.id, line.CoreOwn, wantCore)
			}
			if !maps.Equal(line.GraphQLOwn, wantGraphQL) || line.GraphQLOwn == nil {
				t.Errorf("pass %d's graphql_own of installation %s = %v, want %v", pass+1, installation.id, line.GraphQLOwn, wantGraphQL)
			}
			if len(line.PointsOwn) != 0 || line.PointsOwn == nil {
				t.Errorf("pass %d's graphql_points_own of installation %s = %v, want present and empty", pass+1, installation.id, line.PointsOwn)
			}
			if !maps.Equal(line.PointsBound, wantBound) || line.PointsBound == nil {
				t.Errorf("pass %d's graphql_points_bound of installation %s = %v, want %v", pass+1, installation.id, line.PointsBound, wantBound)
			}
		}
	}

	t.Run("one pass over two installations whose resets differ", func(t *testing.T) {
		acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 50 * time.Second}
		initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", coreAhead: time.Hour}
		github := rateStandIn(t, acme, initech)
		app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
		rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

		_, passes := rig.passes(t, 1, nil)

		lines := passes[0]
		if !slices.Equal(lineIDs(lines), []string{"77", "78"}) {
			t.Fatalf("the pass wrote lines for %v, want 77 and 78", lineIDs(lines))
		}
		checkReadLine(t, github, lines[0], acme)
		checkReadLine(t, github, lines[1], initech)
		if !lines[0].BeforeReset || lines[1].BeforeReset {
			t.Errorf("the pass's lines say before_reset %t for 77, 50 s before its core reset, and %t for 78, an hour before its own; want true and false",
				lines[0].BeforeReset, lines[1].BeforeReset)
		}
	})

	t.Run("a refused and a suspended installation's error lines", func(t *testing.T) {
		acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", permissions: map[string]string{"contents": "write", "metadata": "read"}}
		initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", refused: true, permissions: map[string]string{"metadata": "read"}}
		globex := rateInstallation{id: "79", owner: "globex", repository: "globex/gizmos", suspended: true, permissions: map[string]string{"issues": "write", "metadata": "read"}}
		github := rateStandIn(t, acme, initech, globex)
		app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
		rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

		_, passes := rig.passes(t, 1, nil)

		lines := passes[0]
		if !slices.Equal(lineIDs(lines), []string{"77", "78", "79"}) {
			t.Fatalf("the pass wrote lines for %v, want 77, 78 and 79", lineIDs(lines))
		}
		checkReadLine(t, github, lines[0], acme)
		checkErrorLine(t, lines[1], "403")
		checkErrorLine(t, lines[2], "suspended")
		for n, installation := range []rateInstallation{acme, initech, globex} {
			if !maps.Equal(lines[n].Permissions, installation.permissions) {
				t.Errorf("installation %s's line says permissions %v, want the list's %v", installation.id, lines[n].Permissions, installation.permissions)
			}
		}
	})
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingWritesALineForARefusedInstallation(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", refused: true}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	dues, passes := rig.passes(t, 2, nil)

	checkDueAt(t, "the second pass", dues[0], github.coreReset(acme).Add(-githubrate.BeforeReset))
	for pass, lines := range passes {
		if !slices.Equal(lineIDs(lines), []string{"77", "78"}) {
			t.Fatalf("pass %d wrote lines for installations %v, want 77 and 78 in the order GitHub lists them", pass+1, lineIDs(lines))
		}
		for _, line := range lines {
			if line.AppID != "1" || line.AppSlug != "example-implement" || line.Installations != 2 {
				t.Errorf("pass %d's line for installation %s = %+v, want App 1 example-implement and installations 2", pass+1, line.InstallationID, line)
			}
		}
		checkReadLine(t, github, lines[0], acme)
		if lines[0].BeforeReset != (pass == 1) {
			t.Errorf("pass %d's line for acme says before_reset %t, want %t", pass+1, lines[0].BeforeReset, pass == 1)
		}
		if want := map[string]int{"rate_reading": 3 + pass}; !maps.Equal(lines[0].CoreOwn, want) {
			t.Errorf("pass %d's core_own of acme = %v, want %v", pass+1, lines[0].CoreOwn, want)
		}
		if lines[1].Owner != "initech" {
			t.Errorf("pass %d's second line names owner %q, want initech", pass+1, lines[1].Owner)
		}
		checkErrorLine(t, lines[1], "403")
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingWritesALineForAnAppThatListsNoInstallation(t *testing.T) {
	github := rateStandIn(t)
	rig := newRateRig(t, github, config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", TokenCommand: "exit 1"},
	})

	_, passes := rig.passes(t, 2, nil)

	for pass, lines := range passes {
		if len(lines) != 1 {
			t.Fatalf("pass %d wrote %d lines, want the one line of the App", pass+1, len(lines))
		}
		line := lines[0]
		if line.AppID != "1" || line.AppSlug != "example-implement" || line.Owner != "" || line.InstallationID != "" || line.Installations != 0 {
			t.Errorf("pass %d's line = %+v, want App 1 example-implement, no installation and installations 0", pass+1, line)
		}
		checkErrorLine(t, line, "GET /app/installations listed no installation of the App")
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingSchedulesEachPassByNextOfTheResetsItHolds(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	dues, passes := rig.passes(t, 2, nil)

	beforeReset := github.coreReset(acme).Add(-githubrate.BeforeReset)
	checkDueAt(t, "the second pass", dues[0], beforeReset)
	if len(passes[1]) != 1 || !passes[1][0].BeforeReset {
		t.Fatalf("the second pass wrote %+v, want acme's line read in its core counter's last minute", passes[1])
	}
	if held := rig.reader.heldResets(beforeReset); !slices.EqualFunc(held, []time.Time{github.graphQLReset}, time.Time.Equal) {
		t.Errorf("after the second pass the reading schedules by resets %v, want the GraphQL reset alone", held)
	}
	checkDueAt(t, "the third pass", dues[1], beforeReset.Add(githubrate.Interval))
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingKeepsAnInstallationsKnownResetsWhileItsReadingFails(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 15 * time.Minute}
	for _, tc := range []struct {
		name   string
		second func(github *rateGitHub)
		lines  []string
		held   bool
	}{
		{"its own read fails", func(github *rateGitHub) {
			failing := acme
			failing.bareWorkflows = true
			github.list("1", failing)
		}, []string{"77"}, true},
		{"the App's list fails", func(github *rateGitHub) { github.refuseLists(http.StatusInternalServerError) }, []string{"77"}, true},
		{"it is no longer listed", func(github *rateGitHub) {
			github.list("1", rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", refused: true})
		}, []string{"78"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := rateStandIn(t, acme)
			app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
			rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

			dues, passes := rig.passes(t, 2, func(int) { tc.second(github) })

			checkDueAt(t, "the second pass", dues[0], github.start.Add(githubrate.Interval))
			if ids := lineIDs(passes[1]); !slices.Equal(ids, tc.lines) || passes[1][0].Error == "" {
				t.Fatalf("the second pass wrote %+v, want one failed line for %q", passes[1], tc.lines)
			}
			want := github.start.Add(2 * githubrate.Interval)
			if tc.held {
				want = github.coreReset(acme).Add(-githubrate.BeforeReset)
			}
			checkDueAt(t, "the third pass", dues[1], want)
			if _, kept := rig.reader.installations["1"]["77"]; kept != tc.held {
				t.Errorf("the reading holds acme's installation %t, want %t", kept, tc.held)
			}
		})
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingReadsTheInstallationsInTheirLastMinuteFirst(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 30 * time.Minute}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	dues, passes := rig.passes(t, 2, nil)

	checkDueAt(t, "the second pass", dues[0], github.coreReset(initech).Add(-githubrate.BeforeReset))
	if ids := lineIDs(passes[0]); !slices.Equal(ids, []string{"77", "78"}) {
		t.Errorf("the first pass read %v, want the list's order, 77 then 78", ids)
	}
	if ids := lineIDs(passes[1]); !slices.Equal(ids, []string{"78", "77"}) {
		t.Fatalf("the second pass read %v, want 78, in its last minute, before 77", ids)
	}
	checkReadLine(t, github, passes[1][0], initech)
	checkReadLine(t, github, passes[1][1], acme)
	if !passes[1][0].BeforeReset || passes[1][1].BeforeReset {
		t.Errorf("the second pass's lines say before_reset %t for 78 and %t for 77, want true and false", passes[1][0].BeforeReset, passes[1][1].BeforeReset)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingReadsTheLastMinuteOfEveryAppFirstBySoonestReset(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 90 * time.Second}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
	globex := rateInstallation{id: "87", owner: "globex", repository: "globex/gizmos", coreAhead: 80 * time.Second}
	github := rateStandInFor(t, map[string][]rateInstallation{"1": {acme, initech}, "2": {globex}})
	rig := newRateRig(t, github, config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
	})

	dues, passes := rig.passes(t, 2, nil)

	checkDueAt(t, "the second pass", dues[0], github.coreReset(globex).Add(-githubrate.BeforeReset))
	if ids := lineIDs(passes[0]); !slices.Equal(ids, []string{"77", "78", "87"}) {
		t.Errorf("the first pass read %v, want each App's list in order, 77, 78, then 87", ids)
	}
	if ids := lineIDs(passes[1]); !slices.Equal(ids, []string{"87", "77", "78"}) {
		t.Fatalf("the second pass read %v, want 87 and 77, in their last minute by soonest reset, then 78", ids)
	}
	for n, installation := range []rateInstallation{globex, acme, initech} {
		checkReadLine(t, github, passes[1][n], installation)
	}
	if !passes[1][0].BeforeReset || !passes[1][1].BeforeReset || passes[1][2].BeforeReset {
		t.Errorf("the second pass's lines say before_reset %t, %t and %t, want true, true and false",
			passes[1][0].BeforeReset, passes[1][1].BeforeReset, passes[1][2].BeforeReset)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingWritesALineForEachHeldInstallationOfARefusedList(t *testing.T) {
	t.Run("installations held", func(t *testing.T) {
		acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 70 * time.Second,
			permissions: map[string]string{"contents": "write", "metadata": "read"}}
		initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", permissions: map[string]string{"metadata": "read"}}
		github := rateStandIn(t, acme, initech)
		app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
		rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

		_, passes := rig.passes(t, 2, func(int) { github.refuseLists(http.StatusInternalServerError) })

		if !slices.Equal(lineIDs(passes[1]), []string{"77", "78"}) {
			t.Fatalf("the refused list's pass wrote lines for %v, want 77 and 78", lineIDs(passes[1]))
		}
		for n, installation := range []rateInstallation{acme, initech} {
			line := passes[1][n]
			checkErrorLineAt(t, line, "list the implement App's installations", installation.id == "77")
			if line.AppID != "1" || line.AppSlug != "example-implement" || line.Owner != installation.owner || line.Installations != 2 ||
				!maps.Equal(line.Permissions, installation.permissions) {
				t.Errorf("installation %s's line = %+v, want App 1 example-implement, owner %s, installations 2 and permissions %v",
					installation.id, line, installation.owner, installation.permissions)
			}
		}
	})
	t.Run("none held", func(t *testing.T) {
		github := rateStandIn(t, rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"})
		github.refuseLists(http.StatusInternalServerError)
		app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
		rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

		_, passes := rig.passes(t, 1, nil)

		if len(passes[0]) != 1 || passes[0][0].InstallationID != "" || passes[0][0].Owner != "" {
			t.Fatalf("the pass wrote %+v, want the one line of the App, naming no installation", passes[0])
		}
		checkErrorLine(t, passes[0][0], "list the implement App's installations")
	})
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingBoundsTheErrorOfALongRefusal(t *testing.T) {
	long := `{"message":"` + strings.Repeat("x", 64<<10) + `"}`
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", refused: true, refusalBody: long}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	_, passes := rig.passes(t, 1, nil)

	if len(passes[0]) != 1 {
		t.Fatalf("the pass wrote %d lines, want one", len(passes[0]))
	}
	checkErrorLine(t, passes[0][0], "403")
	if size := len(passes[0][0].Error); size > githubrate.ErrorLimit {
		t.Errorf("the line's error is %d bytes, want at most githubrate.ErrorLimit, %d", size, githubrate.ErrorLimit)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingSendsNothingForAnInstallationASecondaryLimitHolds(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", secondaryWorkflows: true}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	const workflows = "/repos/acme/widgets/actions/workflows"
	var sentByThePass []int

	_, passes := rig.passes(t, 3, func(next int) {
		sentByThePass = append(sentByThePass, github.callsTo("77", workflows))
		if next == 3 {
			rig.clock.set(time.Now().Add(2 * time.Hour))
		}
	})

	if !slices.Equal(sentByThePass, []int{1, 1}) {
		t.Errorf("acme's workflows reads after the first two passes = %v, want 1 and 1: nothing sent while the limit holds", sentByThePass)
	}
	if sent := github.callsTo("77", workflows); sent != 2 {
		t.Errorf("acme's workflows read was sent %d times, want twice: the first pass and the pass after the hold", sent)
	}
	if sent := github.callsTo("77", "/rate_limit"); sent != 0 {
		t.Errorf("acme's GET /rate_limit was sent %d times, want never: each pass that read acme met the limit first", sent)
	}
	for n, pass := range passes {
		byID := map[string]rateLine{}
		for _, line := range pass {
			byID[line.InstallationID] = line
		}
		if len(pass) != 2 || len(byID) != 2 {
			t.Fatalf("pass %d wrote lines for %v, want one for 77 and one for 78", n+1, lineIDs(pass))
		}
		if n < 2 {
			checkReadLine(t, github, byID["78"], initech)
		}
		want := "403"
		if n == 1 {
			want = "secondary rate limit holds installation 77"
		}
		checkErrorLineAt(t, byID["77"], want, n == 1)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingFollowsAListThatChangesBetweenPasses(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
	globex := rateInstallation{id: "79", owner: "globex", repository: "globex/gizmos"}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	_, passes := rig.passes(t, 2, func(int) { github.list("1", initech, globex) })

	if ids := lineIDs(passes[0]); !slices.Equal(ids, []string{"77", "78"}) {
		t.Errorf("the first pass read %v, want 77 and 78", ids)
	}
	if ids := lineIDs(passes[1]); !slices.Equal(ids, []string{"78", "79"}) {
		t.Fatalf("the second pass read %v, want 78 and 79, the list GitHub answers now", ids)
	}
	for _, line := range passes[1] {
		if line.Installations != 2 {
			t.Errorf("the second pass's line for %s says installations %d, want 2", line.InstallationID, line.Installations)
		}
	}
	checkReadLine(t, github, passes[1][0], initech)
	checkReadLine(t, github, passes[1][1], globex)
	if listings := github.callsTo("78", "/installation/repositories"); listings != 1 {
		t.Errorf("initech's repositories were listed %d times, want once: the reading keeps the repository it listed", listings)
	}
	if held := slices.Sorted(maps.Keys(rig.reader.installations["1"])); !slices.Equal(held, []string{"78", "79"}) {
		t.Errorf("the reading holds installations %v, want 78 and 79 alone", held)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingReadsTheCoreCounterFromAListingThatNamesNoRepository(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"an empty list", `{"total_count":0,"repositories":[]}`},
		{"a name that is no repository's", `{"total_count":1,"repositories":[{"full_name":"no-slash"}]}`},
		{"a body that is no JSON", `<html>no JSON</html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", listingBody: tc.body}
			github := rateStandIn(t, acme)
			app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
			rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

			_, passes := rig.passes(t, 1, nil)

			if len(passes[0]) != 1 {
				t.Fatalf("the pass wrote %d lines, want one", len(passes[0]))
			}
			checkReadLine(t, github, passes[0][0], acme)
			if workflows := github.callsTo(acme.id, "/repos/acme/widgets/actions/workflows"); workflows != 0 {
				t.Errorf("the workflows were read %d times, want none: the listing named no repository", workflows)
			}
		})
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingReadsTheCoreCounterFromARefusalInASpentHour(t *testing.T) {
	for _, tc := range []struct {
		name      string
		spend     func(*rateInstallation)
		coreCalls int
		workflows int
	}{
		{"its repository listing refused 403", func(i *rateInstallation) { i.listing = http.StatusForbidden }, 2, 0},
		{"its workflows read refused 403", func(i *rateInstallation) { i.workflows = http.StatusForbidden }, 3, 1},
		{"its workflows read refused 429", func(i *rateInstallation) { i.workflows = http.StatusTooManyRequests }, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
			tc.spend(&acme)
			github := rateStandIn(t, acme)
			app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
			rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

			_, passes := rig.passes(t, 1, nil)

			if len(passes[0]) != 1 {
				t.Fatalf("the pass wrote %d lines, want one", len(passes[0]))
			}
			line := passes[0][0]
			if line.Error != "" || line.CoreUsed == nil || *line.CoreUsed != readingLimit || line.CoreLimit == nil || *line.CoreLimit != readingLimit ||
				line.CoreReset != github.coreReset(acme).UTC().Format(time.RFC3339) {
				t.Fatalf("the line = %+v, want no error and the core counter spent, %d of %d", line, readingLimit, readingLimit)
			}
			if line.GraphQLUsed == nil || *line.GraphQLUsed != graphQLUsed(acme.id) {
				t.Errorf("the line's graphql_used = %v, want %d", line.GraphQLUsed, graphQLUsed(acme.id))
			}
			if want := map[string]int{"rate_reading": tc.coreCalls}; !maps.Equal(line.CoreOwn, want) {
				t.Errorf("the line's core_own = %v, want %v", line.CoreOwn, want)
			}
			if workflows := github.callsTo(acme.id, "/repos/acme/widgets/actions/workflows"); workflows != tc.workflows {
				t.Errorf("the workflows were read %d times, want %d", workflows, tc.workflows)
			}
		})
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingListsTheRepositoriesAgainAfterTheRepositoryAnswers404(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", workflows: http.StatusNotFound}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	_, passes := rig.passes(t, 2, nil)

	for pass, lines := range passes {
		if len(lines) != 1 || lines[0].Error != "" || lines[0].CoreUsed == nil {
			t.Errorf("pass %d wrote %+v, want one line carrying the core counter the 404 names", pass+1, lines)
		}
	}
	if listings := github.callsTo(acme.id, "/installation/repositories"); listings != 2 {
		t.Errorf("acme's repositories were listed %d times over two passes, want twice: the 404 forgets the repository", listings)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingRefusesAReadingThatSpansTwoRateWindows(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	github.whenRateLimitIsRead(func() { rig.clock.set(github.coreReset(acme).Add(time.Second)) })

	_, passes := rig.passes(t, 1, nil)

	if len(passes[0]) != 1 {
		t.Fatalf("the pass wrote %d lines, want one", len(passes[0]))
	}
	checkErrorLine(t, passes[0][0], "the reading spans two rate windows")
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingMarksASpanningReadingInALastMinuteAsBeforeReset(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 29*time.Minute + 50*time.Second}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	github.whenRateLimitIsRead(func() { rig.clock.set(github.coreReset(acme).Add(time.Second)) })

	_, passes := rig.passes(t, 1, nil)

	if len(passes[0]) != 1 {
		t.Fatalf("the pass wrote %d lines, want one", len(passes[0]))
	}
	checkErrorLineAt(t, passes[0][0], "the reading spans two rate windows", true)
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingWritesAnErrorLineForEachFailureBetweenTwoGoodReadings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail  func(*rateInstallation)
		error string
	}{
		{"its token request refused", func(i *rateInstallation) { i.refused = true }, "mint"},
		{"its workflows read naming no core counter", func(i *rateInstallation) { i.bareWorkflows = true }, "core counter"},
		{"its GET /rate_limit refused", func(i *rateInstallation) { i.rateLimit = http.StatusForbidden }, "GET /rate_limit"},
		{"its GET /rate_limit naming no GraphQL counter", func(i *rateInstallation) { i.noGraphQL = true }, "resources.graphql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
			initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
			globex := rateInstallation{id: "79", owner: "globex", repository: "globex/gizmos"}
			tc.fail(&initech)
			github := rateStandIn(t, acme, initech, globex)
			app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
			rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

			_, passes := rig.passes(t, 1, nil)

			lines := passes[0]
			if !slices.Equal(lineIDs(lines), []string{"77", "78", "79"}) {
				t.Fatalf("the pass wrote lines for %v, want 77, 78 and 79", lineIDs(lines))
			}
			checkReadLine(t, github, lines[0], acme)
			checkErrorLine(t, lines[1], tc.error)
			checkReadLine(t, github, lines[2], globex)
		})
	}
}

func TestRateReadingLogsNoStartLineWithoutAKey(t *testing.T) {
	t.Parallel()
	apps := config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", TokenCommand: "exit 1"},
		Review:    config.GitHubApp{AppID: "2", TokenCommand: "exit 1"},
	}
	var logs testlog.Buffer
	reader := newRateReader(nil, githubrate.NewCounter(), apps, "ACME", "", slog.New(slog.NewJSONHandler(&logs, nil)))
	reader.run(context.Background())
	if started := strings.Count(logs.String(), rateReadingStarts); started != 0 {
		t.Errorf("a daemon holding no key says %d times that the reading starts, want never:\n%s", started, logs.String())
	}
	if keyless := strings.Count(logs.String(), rateReadingKeyless); keyless != 2 {
		t.Errorf("the log says %d times that an App holds no key, want once for each of the two:\n%s", keyless, logs.String())
	}
}

func TestRateReadingUsesAKeyHeldByEitherRoleOfASharedApp(t *testing.T) {
	t.Parallel()
	apps := config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", TokenCommand: "exit 1"},
		Review:    config.GitHubApp{AppID: "1", PrivateKey: "a key held by the review role"},
	}
	reader := newRateReader(nil, githubrate.NewCounter(), apps, "ACME", "", quietLogger())
	if len(reader.readable) != 1 || reader.readable[0].role != appauth.Review || len(reader.keyless) != 0 {
		t.Fatalf("the App's reading roles = readable %v, keyless %v, want the review role's key once", reader.readable, reader.keyless)
	}
}

type rateReadCalls struct {
	list func(context.Context, appauth.AppRole) (appauth.AppInstallations, error)
	mint func(context.Context, appauth.AppRole, string) (appauth.Lease, error)
}

func (a rateReadCalls) ListInstallations(ctx context.Context, role appauth.AppRole) (appauth.AppInstallations, error) {
	return a.list(ctx, role)
}

func (a rateReadCalls) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return a.mint(ctx, role, owner)
}

//nolint:paralleltest // newRateRig installs the process-wide REST transport.
func TestRateReadingReadsEveryListedInstallationWithoutProjectRepositories(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	globex := rateInstallation{id: "79", owner: "globex", repository: "globex/gadgets"}
	github := rateStandIn(t, acme, globex)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	for range 2 {
		rig.reader.pass(context.Background())
	}

	lines := rateLines(t, rig.logs.String())
	if !slices.Equal(lineIDs(lines), []string{"77", "79", "77", "79"}) {
		t.Fatalf("the passes wrote lines for %v, want both installations on each pass", lineIDs(lines))
	}
	for i, installation := range []rateInstallation{acme, globex, acme, globex} {
		checkReadLine(t, github, lines[i], installation)
	}
	for _, installation := range []rateInstallation{acme, globex} {
		if calls := github.callsTo(installation.id, "/rate_limit"); calls != 2 {
			t.Errorf("installation %s had %d rate-limit reads, want one per pass", installation.id, calls)
		}
	}
}

func TestTheFirstRateReadingStartsWithoutLiveRepositories(t *testing.T) {
	t.Parallel()
	listed := make(chan appauth.AppRole, 1)
	source := rateReadCalls{list: func(_ context.Context, role appauth.AppRole) (appauth.AppInstallations, error) {
		select {
		case listed <- role:
		default:
		}
		return appauth.AppInstallations{Slug: "example-app"}, nil
	}}
	app := config.GitHubApp{AppID: "1", PrivateKey: "a key"}
	var logs testlog.Buffer
	reader := newRateReader(source, githubrate.NewCounter(), config.GitHubApps{Implement: app, Review: app}, "ACME", "", slog.New(slog.NewJSONHandler(&logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		reader.run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the rate reader to return after its cancel", done)
	}()

	select {
	case role := <-listed:
		if role != appauth.Implement {
			t.Errorf("the first installation list used %s, want the implement App", role)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the reader did not list installations without a live-records read")
	}
}

func TestRateReadingDoesNotStartAListAfterItStops(t *testing.T) {
	t.Parallel()
	calls := 0
	source := rateReadCalls{list: func(context.Context, appauth.AppRole) (appauth.AppInstallations, error) {
		calls++
		return appauth.AppInstallations{}, nil
	}}
	app := config.GitHubApp{AppID: "1", PrivateKey: "a key"}
	reader := newRateReader(source, githubrate.NewCounter(), config.GitHubApps{Implement: app, Review: app}, "ACME", "", quietLogger())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader.run(ctx)
	if calls != 0 {
		t.Fatalf("the stopped reader listed %d Apps, want none", calls)
	}
}

func TestRateReadingBoundsEachListAndEachInstallationOnItsOwn(t *testing.T) {
	t.Parallel()
	var acmeEnded, globexDeadline time.Time
	source := rateReadCalls{
		list: func(ctx context.Context, _ appauth.AppRole) (appauth.AppInstallations, error) {
			if _, bounded := ctx.Deadline(); !bounded {
				t.Error("the installation list has no deadline")
			}
			return appauth.AppInstallations{Slug: "example-app", Installations: []appauth.ListedInstallation{{ID: "77", Owner: "acme"}, {ID: "79", Owner: "globex"}}}, nil
		},
		mint: func(ctx context.Context, _ appauth.AppRole, owner string) (appauth.Lease, error) {
			if owner == "acme" {
				select {
				case <-ctx.Done():
				case <-time.After(time.Minute):
					t.Error("acme's read had no bound that ended")
				}
				acmeEnded = time.Now()
				return appauth.Lease{}, ctx.Err()
			}
			globexDeadline, _ = ctx.Deadline()
			return appauth.Lease{}, errors.New("GitHub refused globex's token")
		},
	}
	app := config.GitHubApp{AppID: "1", PrivateKey: "a key"}
	var logs testlog.Buffer
	reader := newRateReader(source, githubrate.NewCounter(), config.GitHubApps{Implement: app, Review: app}, "ACME", "", slog.New(slog.NewJSONHandler(&logs, nil)))
	reader.readBound = 100 * time.Millisecond

	reader.pass(context.Background())

	lines := rateLines(t, logs.String())
	if !slices.Equal(lineIDs(lines), []string{"77", "79"}) {
		t.Fatalf("the pass wrote lines for %v, want acme's and globex's", lineIDs(lines))
	}
	checkErrorLine(t, lines[0], context.DeadlineExceeded.Error())
	checkErrorLine(t, lines[1], "GitHub refused globex's token")
	if !globexDeadline.After(acmeEnded) {
		t.Errorf("globex's read was bounded until %s, want a bound of its own, ending after acme's ended at %s", globexDeadline, acmeEnded)
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingReadsAtOnceAnInstallationWhoseLastMinuteBeganDuringThePass(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 70 * time.Second}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", coreAhead: time.Hour}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	reads := 0
	github.whenRateLimitIsRead(func() {
		if reads++; reads == 2 {
			rig.clock.set(github.start.Add(30 * time.Second))
		}
	})

	dues, passes := rig.passes(t, 2, nil)

	if ids := lineIDs(passes[0]); !slices.Equal(ids, []string{"77", "78"}) || passes[0][0].BeforeReset {
		t.Fatalf("the first pass wrote %+v, want 77 read 70 s before its reset, not in its last minute, then 78", passes[0])
	}
	checkDueAt(t, "the second pass", dues[0], github.start.Add(30*time.Second))
	if len(passes[1]) == 0 || passes[1][0].InstallationID != "77" || !passes[1][0].BeforeReset {
		t.Fatalf("the second pass wrote %+v, want 77 read first, in its core counter's last minute", passes[1])
	}
	checkReadLine(t, github, passes[1][0], acme)
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingSchedulesNoSecondPassForASampledResetThatDrifts(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 50 * time.Second}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets", coreAhead: 80 * time.Second}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	drifted := acme
	drifted.coreAhead = 51 * time.Second

	dues, passes := rig.passes(t, 2, func(int) { github.list("1", drifted, initech) })

	second := github.coreReset(initech).Add(-githubrate.BeforeReset)
	checkDueAt(t, "the second pass", dues[0], second)
	if ids := lineIDs(passes[1]); !slices.Equal(ids, []string{"78", "77"}) {
		t.Fatalf("the second pass read %v, want 78, whose last minute no line has read, then 77", ids)
	}
	checkReadLine(t, github, passes[1][1], drifted)
	if !passes[1][0].BeforeReset || !passes[1][1].BeforeReset {
		t.Errorf("the second pass's lines say before_reset %t and %t, want both read in their last minute", passes[1][0].BeforeReset, passes[1][1].BeforeReset)
	}
	if held := rig.reader.heldResets(second); !slices.EqualFunc(held, []time.Time{github.graphQLReset, github.graphQLReset}, time.Time.Equal) {
		t.Errorf("the reading schedules by resets %v, want the two GraphQL resets alone: every core reset was read in its last minute", held)
	}
	checkDueAt(t, "the third pass", dues[1], second.Add(githubrate.Interval))
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingSchedulesNoPassAtOnceAfterAFailedTryInALastMinute(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 70 * time.Second}
	for _, tc := range []struct {
		name        string
		second      func(github *rateGitHub)
		error       string
		beforeReset bool
	}{
		{"the installation's reading fails", func(github *rateGitHub) {
			failing := acme
			failing.bareWorkflows = true
			github.list("1", failing)
		}, "core counter", true},
		{"the App's list fails", func(github *rateGitHub) { github.refuseLists(http.StatusInternalServerError) }, "list the implement App's installations", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := rateStandIn(t, acme)
			app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
			rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

			dues, passes := rig.passes(t, 2, func(int) { tc.second(github) })

			second := github.coreReset(acme).Add(-githubrate.BeforeReset)
			checkDueAt(t, "the second pass", dues[0], second)
			if len(passes[1]) != 1 {
				t.Fatalf("the second pass wrote %d lines, want one", len(passes[1]))
			}
			checkErrorLineAt(t, passes[1][0], tc.error, tc.beforeReset)
			if held := rig.reader.heldResets(second); !slices.EqualFunc(held, []time.Time{github.graphQLReset}, time.Time.Equal) {
				t.Errorf("the reading schedules by resets %v, want the GraphQL reset alone: the core reset's last minute was tried", held)
			}
			checkDueAt(t, "the third pass", dues[1], second.Add(githubrate.Interval))
		})
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingKeepsTheCoreResetOfAReadingWhoseGraphQLReadFails(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 70 * time.Second, rateLimit: http.StatusServiceUnavailable}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})

	dues, passes := rig.passes(t, 1, nil)

	if len(passes[0]) != 1 {
		t.Fatalf("the pass wrote %d lines, want one", len(passes[0]))
	}
	checkErrorLine(t, passes[0][0], "GET /rate_limit")
	checkDueAt(t, "the second pass", dues[0], github.coreReset(acme).Add(-githubrate.BeforeReset))
}

// A reading whose own answer names another window of its counter than the one the reading held is
// that window's reading, and no conflict: GitHub keeps several windows of one installation's
// counter at once, the endpoint choosing which one charges a call. For each counter, the second
// pass's read names a window 70 minutes out (core) or three hours out (GraphQL), and the passes
// after it name the first window again. The second pass's line carries no error, the answer's used
// count and reset, and both windows in <counter>_windows, the held window and the answer's, in the
// order of their resets; no github_rate_conflict line is written; the last pass is still due in the
// held window's last minute, and its line says before_reset. The core answer on the second window
// is one of the reading's own calls in that window: the first core window's own count holds every
// other one, and core_own, the sum over every window, holds both.
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestDaemonRateReadingNamesTheOtherWindowItAnswered(t *testing.T) {
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		t.Run(resource, func(t *testing.T) {
			installation := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 15 * time.Minute}
			rawUsed, rawAhead := 4685, 70*time.Minute
			passCount, addedCoreCalls := 3, 1
			if resource == githubrate.GraphQL {
				installation.coreAhead = 2 * time.Hour
				rawUsed, rawAhead = 3477, 3*time.Hour
				passCount, addedCoreCalls = 4, 3
			}
			github := rateStandIn(t, installation)
			heldUsed, heldReset := coreUsed(installation.id), github.coreReset(installation)
			if resource == githubrate.GraphQL {
				heldUsed, heldReset = graphQLUsed(installation.id), github.graphQLReset
			}
			app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
			rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
			dues, passes := rig.passes(t, passCount, func(next int) {
				changed := installation
				if next == 2 {
					if resource == githubrate.Core {
						changed.coreAhead, changed.workflowsUsed = rawAhead, rawUsed
					} else {
						changed.graphQLAhead, changed.graphQLUsed = rawAhead, rawUsed
					}
				}
				github.list("1", changed)
			})
			if len(passes) != passCount {
				t.Fatalf("got %d passes, want %d: %+v", len(passes), passCount, passes)
			}
			for _, pass := range passes {
				if len(pass) != 1 {
					t.Fatalf("want one installation in each pass: %+v", passes)
				}
			}
			second := passes[1][0]
			used, reset, windows := second.CoreUsed, second.CoreReset, second.CoreWindows
			if resource == githubrate.GraphQL {
				used, reset, windows = second.GraphQLUsed, second.GraphQLReset, second.GraphQLWindows
			}
			rawReset := github.start.Add(rawAhead).UTC().Format(time.RFC3339)
			if second.Error != "" || used == nil || *used != rawUsed || reset != rawReset {
				t.Errorf("the second pass's line = %+v, want no error, and %s_used %d and %s_reset %s, the answer's", second, resource, rawUsed, resource, rawReset)
			}
			want := []rateWindow{
				{Used: heldUsed, Limit: readingLimit, Reset: heldReset.UTC().Format(time.RFC3339)},
				{Used: rawUsed, Limit: readingLimit, Reset: rawReset},
			}
			if !slices.EqualFunc(windows, want, func(got, want rateWindow) bool {
				return got.Used == want.Used && got.Limit == want.Limit && got.Reset == want.Reset
			}) {
				t.Errorf("the second pass's %s_windows = %+v, want the held window and the answer's, %+v", resource, windows, want)
			}
			if strings.Contains(rig.logs.String(), `"msg":"github_rate_conflict"`) {
				t.Errorf("the log holds a github_rate_conflict line, want none:\n%s", rig.logs.String())
			}
			checkDueAt(t, "the last pass", dues[passCount-2], heldReset.Add(-githubrate.BeforeReset))
			last := passes[passCount-1][0]
			checkReadLine(t, github, last, installation)
			if !last.BeforeReset {
				t.Errorf("the last pass's line = %+v, want it read in the held window's last minute", last)
			}
			firstWindow := github.coreReset(installation).UTC().Format(time.RFC3339)
			inFirst, summed := 0, 0
			for _, window := range last.CoreWindows {
				summed += window.Own["rate_reading"]
				if window.Reset == firstWindow {
					inFirst = window.Own["rate_reading"]
				}
			}
			wantFirst := passes[0][0].CoreOwn["rate_reading"] + addedCoreCalls
			wantSum := wantFirst
			if resource == githubrate.Core {
				wantSum++
			}
			if inFirst != wantFirst || summed != wantSum || last.CoreOwn["rate_reading"] != wantSum {
				t.Errorf("the last line's own reading calls = %d in the first core window, %d over core_windows and %d in core_own; want %d, %d and %d: %+v",
					inFirst, summed, last.CoreOwn["rate_reading"], wantFirst, wantSum, wantSum, last)
			}
		})
	}
}

// The daemon's reading line names every live window of each counter of an installation: GitHub
// keeps several windows of one installation's core counter at once, the endpoint choosing which one
// charges a call. Before the first pass the outbox reads acme's pull request 1, whose answer names
// a second core window, 25 minutes after the window the reading's own reads name. The first line's
// core_windows holds both, in the order of their resets, each with its used count, limit, reset and
// the daemon's own calls in it; core_own is their sum, and core_reset the window of the reading's
// own answer. The reading reads the last minute of each window: the second pass is due in the
// earlier window's last minute, and after two passes an Interval apart, the fifth in the later
// window's, whose line says before_reset and still names the outbox's call in that window. From
// the third pass on, the reading's own read names the earlier window's next hour, as GitHub's
// answer would once that window has reset.
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestDaemonRateReadingLinesNameEveryLiveWindow(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 5 * time.Minute,
		pullsAhead: 30 * time.Minute, pullsUsed: 803, graphQLAhead: 2 * time.Hour}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	outbox := githubrate.WithCaller(context.Background(), "outbox")
	lease, err := rig.tokens.Token(outbox, appauth.Implement, "acme")
	if err != nil {
		t.Fatalf("mint acme's write token: %v", err)
	}
	if err := (githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(github.url, ghrepo.MustParse("acme/widgets"))}).Get(outbox, "/pulls/1", nil); err != nil {
		t.Fatalf("read acme/widgets#1: %v", err)
	}
	earlier, later := github.coreReset(acme), github.start.Add(acme.pullsAhead)
	nextHour := acme
	nextHour.coreAhead = 65 * time.Minute

	dues, passes := rig.passes(t, 5, func(next int) {
		if next == 3 {
			github.list("1", nextHour)
		}
	})

	for pass, lines := range passes {
		if len(lines) != 1 {
			t.Fatalf("pass %d wrote %+v, want acme's one line", pass+1, lines)
		}
	}
	sameWindow := func(got, want rateWindow) bool {
		return got.Used == want.Used && got.Limit == want.Limit && got.Reset == want.Reset && maps.Equal(got.Own, want.Own)
	}
	first := passes[0][0]
	want := []rateWindow{
		{Used: coreUsed(acme.id), Limit: readingLimit, Reset: earlier.UTC().Format(time.RFC3339), Own: map[string]int{"outbox": 1, "rate_reading": 2}},
		{Used: acme.pullsUsed, Limit: readingLimit, Reset: later.UTC().Format(time.RFC3339), Own: map[string]int{"outbox": 1}},
	}
	if !slices.EqualFunc(first.CoreWindows, want, sameWindow) {
		t.Errorf("the first line's core_windows = %+v, want the reading's window and the pull request's, %+v", first.CoreWindows, want)
	}
	if wantOwn := map[string]int{"outbox": 2, "rate_reading": 2}; !maps.Equal(first.CoreOwn, wantOwn) {
		t.Errorf("the first line's core_own = %v, want %v, the sum over both windows", first.CoreOwn, wantOwn)
	}
	if first.CoreReset != earlier.UTC().Format(time.RFC3339) {
		t.Errorf("the first line's core_reset = %q, want %s, the window of the reading's own answer", first.CoreReset, earlier.UTC().Format(time.RFC3339))
	}
	graphQL := github.start.Add(acme.graphQLAhead).UTC().Format(time.RFC3339)
	if len(first.GraphQLWindows) != 1 || first.GraphQLWindows[0].Reset != graphQL {
		t.Errorf("the first line's graphql_windows = %+v, want the one window that resets at %s", first.GraphQLWindows, graphQL)
	}
	for pass, lines := range passes {
		if lines[0].Error != "" {
			t.Errorf("pass %d's line carries error %q, want acme's counters", pass+1, lines[0].Error)
		}
	}
	lastMinute := earlier.Add(-githubrate.BeforeReset)
	for n, want := range []time.Time{lastMinute, lastMinute.Add(githubrate.Interval), lastMinute.Add(2 * githubrate.Interval), later.Add(-githubrate.BeforeReset)} {
		checkDueAt(t, fmt.Sprintf("pass %d", n+2), dues[n], want)
	}
	var beforeReset []bool
	for _, lines := range passes {
		beforeReset = append(beforeReset, lines[0].BeforeReset)
	}
	if !slices.Equal(beforeReset, []bool{false, true, false, false, true}) {
		t.Errorf("the lines say before_reset %v, want only the second, in the earlier window's last minute, and the fifth, in the later window's", beforeReset)
	}
	var named bool
	for _, window := range passes[4][0].CoreWindows {
		named = named || (window.Reset == later.UTC().Format(time.RFC3339) && maps.Equal(window.Own, map[string]int{"outbox": 1}))
	}
	if !named {
		t.Errorf("the fifth line's core_windows = %+v, want the later window with the outbox's one call", passes[4][0].CoreWindows)
	}
}

// A reading that reads no counter still keeps the last minute of every window the daemon's own
// calls hold. Before the first pass the outbox reads acme's pull request 1, whose answer names a
// core window five minutes on; GitHub then refuses the reading's token request, so the first pass
// reads no counter and its line carries the failure. The second pass is due in that window's last
// minute, not an Interval later: the counter's windows are read whether or not a probe was
// answered, and a reading that read no counter keeps them (githubrate.Resets.Read).
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestADaemonReadingThatReadsNoCounterKeepsTheWindowsItsCallsHold(t *testing.T) {
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: 30 * time.Minute,
		pullsAhead: 5 * time.Minute, pullsUsed: 803, graphQLAhead: 2 * time.Hour}
	github := rateStandIn(t, acme)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	outbox := githubrate.WithCaller(context.Background(), "outbox")
	lease, err := rig.tokens.Token(outbox, appauth.Implement, "acme")
	if err != nil {
		t.Fatalf("mint acme's write token: %v", err)
	}
	if err := (githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(github.url, ghrepo.MustParse("acme/widgets"))}).Get(outbox, "/pulls/1", nil); err != nil {
		t.Fatalf("read acme/widgets#1: %v", err)
	}
	refused := acme
	refused.refused = true
	github.list("1", refused)

	dues, passes := rig.passes(t, 2, nil)

	if len(passes[0]) != 1 || passes[0][0].Error == "" {
		t.Fatalf("the first pass wrote %+v, want acme's one line with the refused token's failure", passes[0])
	}
	checkDueAt(t, "pass 2", dues[0], github.start.Add(acme.pullsAhead).Add(-githubrate.BeforeReset))
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
func TestRateReadingWritesEachResetsOwnUsedCount(t *testing.T) {
	earlier := rateInstallation{id: "50", owner: "acme", repository: "acme/widgets", coreAhead: 59 * time.Minute}
	github := rateStandIn(t, earlier)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	later := earlier
	later.coreAhead, later.workflowsUsed = 63*time.Minute, 2

	_, passes := rig.passes(t, 2, func(int) { github.list("1", later) })

	for i, want := range []struct {
		used  int
		reset time.Time
	}{{500, github.coreReset(earlier)}, {2, github.coreReset(later)}} {
		if len(passes[i]) != 1 {
			t.Fatalf("pass %d wrote %d lines, want one", i+1, len(passes[i]))
		}
		line, reset := passes[i][0], want.reset.UTC().Format(time.RFC3339)
		if line.Error != "" || line.CoreUsed == nil || *line.CoreUsed != want.used || line.CoreReset != reset {
			used := "no count"
			if line.CoreUsed != nil {
				used = strconv.Itoa(*line.CoreUsed)
			}
			t.Errorf("pass %d's line says core_used %s under %s (error %q), want %d under %s", i+1, used, line.CoreReset, line.Error, want.used, reset)
		}
	}
	var core []githubrate.Window
	for _, window := range rig.counter.Windows("50") {
		if window.Resource == githubrate.Core {
			core = append(core, window)
		}
	}
	want := []githubrate.Window{
		{Resource: githubrate.Core, Limit: readingLimit, Remaining: readingLimit - 500, Used: 500, Reset: github.coreReset(earlier).UTC()},
		{Resource: githubrate.Core, Limit: readingLimit, Remaining: readingLimit - 2, Used: 2, Reset: github.coreReset(later).UTC()},
	}
	if !slices.EqualFunc(core, want, func(a, b githubrate.Window) bool {
		return a.Resource == b.Resource && a.Limit == b.Limit && a.Remaining == b.Remaining && a.Used == b.Used && a.Reset.Equal(b.Reset)
	}) {
		t.Errorf("the github_rate message's core windows are %+v, want %+v", core, want)
	}
}

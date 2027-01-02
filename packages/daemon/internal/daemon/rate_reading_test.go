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
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/roundtrip"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type rateInstallation struct {
	id, owner, repository string
	coreAhead             time.Duration
	permissions           map[string]string
}

const readingLimit = 5000

var rateSlugs = map[string]string{"1": "example-implement", "2": "example-review"}

type rateGitHub struct {
	url, key            string
	start, graphQLReset time.Time

	mu       sync.Mutex
	listed   map[string][]rateInstallation
	byID     map[string]rateInstallation
	tokens   map[string]string
	requests []string
}

func rateStandIn(t *testing.T, installations ...rateInstallation) *rateGitHub {
	t.Helper()
	return rateStandInFor(t, map[string][]rateInstallation{"1": installations})
}

func rateStandInFor(t *testing.T, listed map[string][]rateInstallation) *rateGitHub {
	t.Helper()
	return rateStandInWithAnswer(t, listed, nil)
}

func rateTestPrivateKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func rateStandInWithAnswer(t *testing.T, listed map[string][]rateInstallation, answer func(http.ResponseWriter, *http.Request, rateInstallation, time.Time) bool) *rateGitHub {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	github := &rateGitHub{
		key:          rateTestPrivateKey(t),
		start:        now,
		graphQLReset: now.Add(30 * time.Minute),
		listed:       listed,
		byID:         map[string]rateInstallation{},
		tokens:       map[string]string{},
	}
	for _, installations := range listed {
		for _, installation := range installations {
			github.byID[installation.id] = installation
		}
	}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		github.mu.Lock()
		github.requests = append(github.requests, r.Method+" "+r.URL.Path)
		github.mu.Unlock()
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
			installations, known := github.listed[app]
			if !known {
				githubtest.Unexpected(t, w, r)
				return
			}
			entries := make([]string, 0, len(installations))
			for _, installation := range installations {
				granted := installation.permissions
				if granted == nil {
					granted = map[string]string{"contents": "read", "metadata": "read"}
				}
				permissions, _ := json.Marshal(granted)
				entries = append(entries, fmt.Sprintf(`{"id":%s,"app_slug":%q,"account":{"login":%q},"permissions":%s,"suspended_at":null}`,
					installation.id, rateSlugs[app], installation.owner, permissions))
			}
			fmt.Fprintf(w, "[%s]", strings.Join(entries, ","))
		case strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			owner, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
			for _, installation := range github.listed[jwtIssuer(t, r)] {
				if installation.owner == owner {
					fmt.Fprintf(w, `{"id":%s}`, installation.id)
					return
				}
			}
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			if _, known := github.byID[id]; !known {
				githubtest.Unexpected(t, w, r)
				return
			}
			github.mu.Lock()
			token := fmt.Sprintf("fixture-installation-%s-%d", id, len(github.tokens)+1)
			github.tokens[token] = id
			github.mu.Unlock()
			mintedToken(w, token, exchangeBody(t, r))
		case strings.HasPrefix(r.URL.Path, "/app/installations/"):
			id := strings.TrimPrefix(r.URL.Path, "/app/installations/")
			fmt.Fprintf(w, `{"id":%s,"permissions":{"actions":"write","attestations":"read","checks":"write","contents":"write","issues":"write","metadata":"read","pull_requests":"write","security_events":"write","statuses":"write","workflows":"write"},"suspended_at":null}`, id)
		default:
			_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			github.mu.Lock()
			id, ok := github.tokens[token]
			github.mu.Unlock()
			if !ok {
				githubtest.Unexpected(t, w, r)
				return
			}
			installation := github.byID[id]
			reset := github.start.Add(installation.coreAhead)
			if installation.coreAhead == 0 {
				reset = github.start.Add(time.Hour)
			}
			if answer == nil || !answer(w, r, installation, reset) {
				github.answer(t, w, r, installation, reset)
			}
		}
	}})
	return github
}

func (g *rateGitHub) sent() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *rateGitHub) answer(t *testing.T, w http.ResponseWriter, r *http.Request, installation rateInstallation, reset time.Time) {
	t.Helper()
	repository := "/repos/" + installation.repository
	used, _ := strconv.Atoi(installation.id)
	switch r.URL.Path {
	case "/graphql":
		counterHeaders(w, githubrate.GraphQL, used, g.graphQLReset)
		fmt.Fprint(w, `{"data":{"viewer":{"login":"example-implement[bot]"}}}`)
	case "/installation/repositories":
		counterHeaders(w, githubrate.Core, 10*used, reset)
		fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, installation.repository)
	case "/users/example-implement[bot]", "/users/example-review[bot]":
		fmt.Fprint(w, `{"id":42}`)
	case repository:
		counterHeaders(w, githubrate.Core, 10*used, reset)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, installation.repository)
	case repository + "/pulls/1":
		counterHeaders(w, githubrate.Core, 10*used, reset)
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

func startTestRateReader(t *testing.T, reader *rateReader) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader.start(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	testwait.Eventually(t, "the boot installation list to finish", func() bool { return reader.listed.Load() != nil })
}

//nolint:paralleltest // countingTokens sets the process-wide GitHub REST transport.
func TestRateReadingIsOneJSONLine(t *testing.T) {
	github := rateStandIn(t,
		rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", permissions: map[string]string{"contents": "write"}},
		rateInstallation{id: "79", owner: "globex", repository: "globex/widgets"},
	)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	apps := config.GitHubApps{Implement: app, Review: app}
	tokens, counter := rateTokens(t, github, apps)
	logs := &testlog.Buffer{}
	reader := newRateReader(tokens, counter, apps, "ACME", slog.New(slog.NewJSONHandler(logs, nil)))
	startTestRateReader(t, reader)

	if got, want := github.sent(), []string{"GET /app/installations"}; !slices.Equal(got, want) {
		t.Fatalf("the reader sent %v at startup, want %v", got, want)
	}
	if got, want := reader.listedScopes(), []githubrateevents.Scope{
		githubrateevents.InstallationScope(1, 77, "acme"), githubrateevents.InstallationScope(1, 79, "globex"),
	}; !slices.Equal(got, want) {
		t.Fatalf("the event scopes after boot are %+v, want %+v", got, want)
	}
	if lines := rateLines(t, logs.String()); len(lines) != 0 {
		t.Fatalf("the boot listing wrote installation readings before any installation replied: %+v", lines)
	}

	ctx := githubrate.WithCaller(testwait.Context(t), callerOutbox)
	lease, err := tokens.ReadToken(ctx, appauth.Implement, "acme")
	if err != nil || lease.Installation != "77" {
		t.Fatalf("mint for acme = installation %q, %v, want 77", lease.Installation, err)
	}
	client := githubrest.Client{Token: lease.Token, API: github.url + "/repos/acme/widgets"}
	before := len(github.sent())
	const calls = 12
	for range calls {
		if err := client.Get(ctx, "/pulls/1", nil); err != nil {
			t.Fatalf("ordinary pull request read: %v", err)
		}
	}
	want := make([]string, calls)
	for n := range want {
		want[n] = "GET /repos/acme/widgets/pulls/1"
	}
	if got := github.sent()[before:]; !slices.Equal(got, want) {
		t.Errorf("%d ordinary calls sent %v, want one request per call", calls, got)
	}
	lines := rateLines(t, logs.String())
	if len(lines) != 1 {
		t.Fatalf("%d ordinary replies wrote %d lines, want 1 for acme and none for globex: %+v", calls, len(lines), lines)
	}
	line := lines[0]
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if line.Program != "daemon" || line.Process != host || line.Project != "ACME" || line.AppID != "1" || line.AppSlug != "example-implement" ||
		line.Owner != "acme" || line.InstallationID != "77" || line.Installations != 2 || !maps.Equal(line.Permissions, map[string]string{"contents": "write"}) {
		t.Errorf("line has the wrong installation identity: %+v", line)
	}
	if line.Error != "" || line.BeforeReset || line.CoreUsed == nil || *line.CoreUsed != 770 || line.CoreLimit == nil || *line.CoreLimit != 5000 ||
		line.CoreReset != github.start.Add(time.Hour).UTC().Format(time.RFC3339) || line.CoreOwn[callerOutbox] != 1 || line.GraphQLLimit == nil || *line.GraphQLLimit != 0 {
		t.Errorf("line should record the first REST reply and show an unknown GraphQL counter: %+v", line)
	}
}

//nolint:paralleltest // countingRateReader sets the process-wide GitHub REST transport.
func TestRateReadingDoesNotRelistForAKeylessApp(t *testing.T) {
	const keylessToken, unknownToken = "fixture-keyless-token", "fixture-unknown-token"
	start := time.Now()
	clock := &rateClock{at: start}
	var jwtRequests, ordinaryRequests atomic.Int32
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
		path := request.URL.Path
		auth := request.Header.Get("Authorization")
		if strings.Count(auth, ".") == 2 {
			jwtRequests.Add(1)
			if issuer := jwtIssuer(t, request); issuer != "1" || request.Method != http.MethodGet || path != "/app/installations" {
				t.Errorf("App %s signed %s %s, want App 1's installation list", issuer, request.Method, path)
				githubtest.Unexpected(t, w, request)
				return
			}
			fmt.Fprint(w, `[{"id":77,"app_slug":"example-implement","account":{"login":"acme"},"permissions":{"metadata":"read"}}]`)
			return
		}
		_, token, _ := strings.Cut(auth, " ")
		if request.Method == http.MethodGet && path == "/repos/globex/gizmos/pulls/1" && (token == keylessToken || token == unknownToken) {
			ordinaryRequests.Add(1)
			counterHeaders(w, githubrate.Core, 17, start.Add(2*time.Hour))
			fmt.Fprint(w, `{"number":1}`)
			return
		}
		if token != keylessToken {
			githubtest.Unexpected(t, w, request)
			return
		}
		switch path {
		case "/graphql":
			fmt.Fprint(w, `{"data":{"viewer":{"login":"example-review[bot]"}}}`)
		case "/apps/example-review":
			fmt.Fprint(w, `{"id":2,"slug":"example-review"}`)
		case "/users/example-review[bot]":
			fmt.Fprint(w, `{"id":42}`)
		default:
			githubtest.Unexpected(t, w, request)
		}
	}})
	expires := start.Add(2 * time.Hour).UTC().Format(time.RFC3339)
	command := fmt.Sprintf(`printf '%%s' '{"installations":{"globex":{"installation_id":79,"token":%q,"expires_at":%q}}}'`, keylessToken, expires)
	apps := config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: rateTestPrivateKey(t)},
		Review:    config.GitHubApp{AppID: "2", TokenCommand: command},
	}
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	tokens, reader := countingRateReader(apps, github, "ACME", nil, quietLogger())
	t.Cleanup(tokens.Close)
	reader.now = clock.now
	startTestRateReader(t, reader)
	if got := jwtRequests.Load(); got != 1 {
		t.Fatalf("boot made %d App-signed requests, want 1", got)
	}
	ctx := githubrate.WithCaller(testwait.Context(t), callerOutbox)
	lease, err := tokens.ReadToken(ctx, appauth.Review, "globex")
	if err != nil || lease.Installation != "79" {
		t.Fatalf("the keyless App released installation %q, %v, want 79", lease.Installation, err)
	}
	call := func(token string) {
		t.Helper()
		client := githubrest.Client{Token: token, API: github + "/repos/globex/gizmos"}
		if err := client.Get(ctx, "/pulls/1", nil); err != nil {
			t.Fatal(err)
		}
	}
	for minute := range 60 {
		clock.set(start.Add(time.Duration(minute) * time.Minute))
		call(lease.Token)
	}
	if got := ordinaryRequests.Load(); got != 60 {
		t.Fatalf("the fixture answered %d ordinary requests, want 60", got)
	}
	if windows := reader.counter.Windows("79"); len(windows) != 1 {
		t.Fatalf("the counter has %d windows for the keyless installation, want 1 from its replies", len(windows))
	}
	if testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return jwtRequests.Load() != 1 }) {
		t.Fatalf("an hour of keyless replies made %d App-signed requests, want only the startup listing", jwtRequests.Load())
	}

	clock.set(start.Add(time.Hour))
	before := reader.listed.Load()
	reader.counter.Register(unknownToken, "81")
	call(unknownToken)
	testwait.Eventually(t, "the unknown installation to trigger a re-list", func() bool { return reader.listed.Load() != before })
	if got := jwtRequests.Load(); got != 2 {
		t.Fatalf("after the unknown reply the fixture saw %d App-signed requests, want startup plus one re-list", got)
	}
}

//nolint:paralleltest // countingTokens sets the process-wide GitHub REST transport.
func TestRateReadingLetsTheFirstRequestThroughWithoutAReply(t *testing.T) {
	logs := &testlog.Buffer{}
	github := rateStandInWithAnswer(t, map[string][]rateInstallation{
		"1": {{id: "77", owner: "acme", repository: "acme/widgets"}},
	}, func(w http.ResponseWriter, r *http.Request, _ rateInstallation, _ time.Time) bool {
		if r.URL.Path != "/repos/acme/widgets/pulls/1" {
			return false
		}
		if strings.Contains(logs.String(), githubrate.Msg) {
			t.Error("the installation already had a reading before the pull request replied")
		}
		w.WriteHeader(http.StatusNoContent)
		return true
	})
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	apps := config.GitHubApps{Implement: app, Review: app}
	tokens, counter := rateTokens(t, github, apps)
	reader := newRateReader(tokens, counter, apps, "ACME", slog.New(slog.NewJSONHandler(logs, nil)))
	startTestRateReader(t, reader)
	ctx := githubrate.WithCaller(testwait.Context(t), callerOutbox)
	lease, err := tokens.ReadToken(ctx, appauth.Implement, "acme")
	if err != nil || lease.Installation != "77" {
		t.Fatalf("mint for acme = installation %q, %v, want 77", lease.Installation, err)
	}
	if windows := counter.Windows("77"); len(windows) != 0 {
		t.Fatalf("before the request the counter knows windows %+v, want none", windows)
	}
	before := len(github.sent())
	client := githubrest.Client{Token: lease.Token, API: github.url + "/repos/acme/widgets"}
	if err := client.Get(ctx, "/pulls/1", nil); err != nil {
		t.Fatal(err)
	}
	if got, want := github.sent()[before:], []string{"GET /repos/acme/widgets/pulls/1"}; !slices.Equal(got, want) {
		t.Errorf("first call sent %v, want %v", got, want)
	}
	if got := rateLines(t, logs.String()); len(got) != 0 {
		t.Errorf("a reply without rate headers wrote %+v, want no reading", got)
	}
}

func TestRateReadingUsesAKeyHeldByEitherRoleOfASharedApp(t *testing.T) {
	t.Parallel()
	logs := &testlog.Buffer{}
	apps := config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", TokenCommand: "exit 1", AppOperationsURL: "https://cipher.invalid"},
		Review:    config.GitHubApp{AppID: "1", PrivateKey: "key"},
	}
	reader := newRateReader(rateListFunc(func(_ context.Context, role appauth.AppRole) (appauth.AppInstallations, error) {
		if role != appauth.Review {
			t.Errorf("listed using the %s role, want the keyed review role", role)
		}
		return appauth.AppInstallations{Slug: "example-app"}, nil
	}), githubrate.NewCounter(), apps, "ACME", slog.New(slog.NewJSONHandler(logs, nil)))
	startTestRateReader(t, reader)
	if lines := rateLines(t, logs.String()); len(lines) != 1 || lines[0].AppID != "1" || lines[0].AppSlug != "example-app" ||
		lines[0].InstallationID != "" || !strings.Contains(lines[0].Error, "listed no installation") {
		t.Errorf("one empty list of the shared App should write one App-level error, got %+v", lines)
	}
}

type rateListFunc func(context.Context, appauth.AppRole) (appauth.AppInstallations, error)

func (f rateListFunc) ListInstallations(ctx context.Context, role appauth.AppRole) (appauth.AppInstallations, error) {
	return f(ctx, role)
}

func rateReply(t *testing.T, counter *githubrate.Counter, installation string) {
	t.Helper()
	token := "fixture-token-" + installation
	counter.Register(token, installation)
	client := http.Client{Transport: counter.Transport("", roundtrip.Func(func(*http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		counterHeaders(w, githubrate.Core, 17, time.Now().Add(time.Hour))
		return &http.Response{StatusCode: http.StatusOK, Header: w.Header(), Body: http.NoBody}, nil
	}))}
	request, err := http.NewRequestWithContext(githubrate.WithCaller(testwait.Context(t), callerOutbox), http.MethodGet, "https://github.invalid/repos/acme/widgets/pulls/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
}

func TestRateReadingRelistsAfterAnUnlistedReply(t *testing.T) {
	t.Parallel()
	for _, failBoot := range []bool{false, true} {
		t.Run(fmt.Sprint("boot listing fails = ", failBoot), func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			clock := &rateClock{at: start}
			counter := githubrate.NewCounter()
			logs := &testlog.Buffer{}
			var calls atomic.Int32
			began, release := make(chan struct{}), make(chan struct{})
			apps := config.GitHubApps{Implement: config.GitHubApp{AppID: "1"}, Review: config.GitHubApp{AppID: "2"}}
			source := rateListFunc(func(ctx context.Context, role appauth.AppRole) (appauth.AppInstallations, error) {
				if tag := githubrate.CallerOf(ctx); tag != callerRateReading {
					t.Errorf("listing used caller %q, want %q", tag, callerRateReading)
				}
				if until, ok := ctx.Deadline(); !ok || time.Until(until) > rateReadBound || time.Until(until) <= 0 {
					t.Errorf("listing deadline = %v, want within %s", until, rateReadBound)
				}
				switch calls.Add(1) {
				case 1:
					if role != appauth.Implement {
						t.Errorf("first list was for %s, want implement", role)
					}
					if failBoot {
						return appauth.AppInstallations{}, errors.New("listing refused by fixture")
					}
					return appauth.AppInstallations{Slug: "example-implement", Installations: []appauth.ListedInstallation{
						{ID: "78", Owner: "initech"}, {ID: "80", Owner: "suspended", Suspended: true, Permissions: map[string]string{"metadata": "read"}},
					}}, nil
				case 2, 4:
					if role != appauth.Review {
						t.Errorf("list was for %s, want review", role)
					}
					return appauth.AppInstallations{Slug: "example-review", Installations: []appauth.ListedInstallation{{ID: "87", Owner: "acme"}}}, nil
				case 3:
					if role != appauth.Implement {
						t.Errorf("first re-list was for %s, want implement", role)
					}
					close(began)
					select {
					case <-release:
					case <-ctx.Done():
						return appauth.AppInstallations{}, ctx.Err()
					}
					return appauth.AppInstallations{Slug: "example-implement", Installations: []appauth.ListedInstallation{{ID: "79", Owner: "globex"}, {ID: "80", Owner: "suspended", Suspended: true, Permissions: map[string]string{"metadata": "read"}}}}, nil
				default:
					t.Errorf("unexpected list of the %s App", role)
					return appauth.AppInstallations{}, errors.New("unexpected re-list")
				}
			})
			reader := newRateReader(source, counter, apps, "ACME", slog.New(slog.NewJSONHandler(logs, nil)))
			reader.now = clock.now
			startTestRateReader(t, reader)
			lines := rateLines(t, logs.String())
			if len(lines) != 1 || lines[0].AppID != "1" || lines[0].CoreUsed != nil {
				t.Fatalf("boot errors = %+v, want one error without counters for the implement App", lines)
			}
			if failBoot && (lines[0].InstallationID != "" || !strings.Contains(lines[0].Error, "listing refused by fixture")) {
				t.Errorf("boot error = %+v, want the app-level listing refusal", lines[0])
			}
			if !failBoot && (lines[0].InstallationID != "80" || lines[0].Owner != "suspended" || lines[0].Installations != 2 ||
				lines[0].Permissions["metadata"] != "read" || lines[0].Error != "GitHub lists the installation as suspended, and mints no token of a suspended installation") {
				t.Errorf("boot error = %+v, want the suspended installation's identity and error", lines[0])
			}

			rateReply(t, counter, "79")
			clock.set(start.Add(githubrate.Interval))
			if !failBoot {
				rateReply(t, counter, "80")
				if testwait.Holds(100*time.Millisecond, testwait.Poll, func() bool { return calls.Load() != 2 }) {
					t.Fatal("a suspended installation triggered a re-list")
				}
			}
			rateReply(t, counter, "79")
			select {
			case <-began:
			case <-testwait.Context(t).Done():
				t.Fatal("the unlisted installation's reply did not start a re-list")
			}
			clock.set(start.Add(2 * githubrate.Interval))
			for range 5 {
				rateReply(t, counter, "79")
			}
			if got := calls.Load(); got != 3 {
				t.Errorf("the in-flight re-list overlapped %d other App listings", got-3)
			}
			if got := rateLines(t, logs.String()); len(got) != 1 {
				t.Errorf("an unlisted reply wrote a reading before the list completed: %+v", got)
			}
			close(release)
			want := []githubrateevents.Scope{githubrateevents.InstallationScope(1, 79, "globex"), githubrateevents.InstallationScope(1, 80, "suspended"), githubrateevents.InstallationScope(2, 87, "acme")}
			testwait.Eventually(t, "both Apps' refreshed event scopes", func() bool { return slices.Equal(reader.listedScopes(), want) })
			rateReply(t, counter, "79")
			rateReply(t, counter, "81")
			if testwait.Holds(100*time.Millisecond, testwait.Poll, func() bool { return calls.Load() != 4 }) {
				t.Errorf("a second unlisted reply inside the interval started another list: %d lists", calls.Load())
			}
			lines = rateLines(t, logs.String())
			if len(lines) != 3 || lines[1].InstallationID != "80" || lines[1].Error == "" || lines[2].InstallationID != "79" || lines[2].Owner != "globex" || lines[2].CoreUsed == nil || *lines[2].CoreUsed != 17 {
				t.Errorf("after the new list, want a suspension line and a reading of globex's first listed reply, got %+v", lines)
			}
		})
	}
}

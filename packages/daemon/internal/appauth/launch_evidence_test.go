package appauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

var launchEvidenceStart = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

type fakeAppGitHub struct {
	url    string
	client *http.Client

	mu    sync.Mutex
	now   time.Time
	down  func(at time.Time) bool
	asked map[string]int
}

func newFakeAppGitHub(t *testing.T) (*fakeAppGitHub, *Manager) {
	t.Helper()
	_, privatePEM := testAppKey(t)
	g := &fakeAppGitHub{now: launchEvidenceStart, down: func(time.Time) bool { return false }, asked: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.asked[r.Method+" "+r.URL.Path]++
		now, down := g.now, g.down(g.now)
		g.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		switch r.URL.Path {
		case "/app/installations":
			fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
		case "/app/installations/77":
			fmt.Fprint(w, installationGranting("77", grantedEverythingAsked))
		case "/app/installations/77/access_tokens":
			_, asked := askedInExchange(t, r)
			fmt.Fprint(w, mintedFor("installation-token", now.Add(time.Hour), asked.Permissions))
		case "/app":
			fmt.Fprint(w, `{"slug":"legion-reviewer"}`)
		case "/users/legion-reviewer[bot]":
			fmt.Fprint(w, `{"id":100000002}`)
		default:
			t.Errorf("unexpected GitHub path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	g.url, g.client = server.URL, server.Client()
	manager := New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "12345", PrivateKey: privatePEM},
		Review:    config.GitHubApp{AppID: "67890", PrivateKey: privatePEM},
	}, Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: g.clock, Log: quietBundleLog()})
	t.Cleanup(manager.Close)
	return g, manager
}

func (g *fakeAppGitHub) clock() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.now
}

func (g *fakeAppGitHub) advance(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = g.now.Add(d)
}

func (g *fakeAppGitHub) failWhile(down func(at time.Time) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down = down
}

func (g *fakeAppGitHub) requests() launchRequests {
	g.mu.Lock()
	defer g.mu.Unlock()
	counted := launchRequests{paths: map[string]int{}}
	for path, n := range g.asked {
		counted.paths[path] = n
		counted.total += n
	}
	return counted
}

type launchRequests struct {
	total int
	paths map[string]int
}

func (r launchRequests) listings() int { return r.paths["GET /app/installations"] }

func (r launchRequests) String() string {
	names := make([]string, 0, len(r.paths))
	for path, n := range r.paths {
		names = append(names, fmt.Sprintf("%s=%d", path, n))
	}
	sort.Strings(names)
	return fmt.Sprintf("%d total (%s)", r.total, strings.Join(names, ", "))
}

func (r launchRequests) exceeds(main launchRequests) []string {
	var over []string
	if r.total > main.total {
		over = append(over, fmt.Sprintf("total %d > %d", r.total, main.total))
	}
	for path, n := range r.paths {
		if n > main.paths[path] {
			over = append(over, fmt.Sprintf("%s %d > %d", path, n, main.paths[path]))
		}
	}
	sort.Strings(over)
	return over
}

type launchChain interface {
	Spawn()
	Relaunch()
	Running()
}

type unboundChain struct{}

func (unboundChain) Spawn()    {}
func (unboundChain) Relaunch() {}
func (unboundChain) Running()  {}

const (
	emulatedLaunchBackoff = 2 * time.Second
	emulatedWaitBound     = time.Hour
	emulatedRetryFirst    = time.Minute
	emulatedRetryMax      = 30 * time.Minute
)

type emulatedKeeper struct {
	g          *fakeAppGitHub
	chain      launchChain
	credential runtime.ControllerCredential
	dies       func(launch int) bool
	launches   int
}

func (k *emulatedKeeper) run(t *testing.T, until time.Time) bool {
	t.Helper()
	var retryAt time.Time
	var backoff time.Duration
	k.chain.Spawn()
	for {
		if k.launch(t) {
			k.chain.Running()
			return true
		}
		now := k.g.clock()
		if retryAt.IsZero() {
			backoff = emulatedRetryFirst
			retryAt = now.Add(backoff)
		}
		if now.Before(retryAt) {
			k.g.advance(retryAt.Sub(now))
		}
		if !k.g.clock().Before(until) {
			return false
		}
		backoff = min(2*backoff, emulatedRetryMax)
		retryAt = k.g.clock().Add(backoff)
		k.chain.Relaunch()
	}
}

func (k *emulatedKeeper) launch(t *testing.T) bool {
	t.Helper()
	var since time.Time
	for waits := 1; ; waits++ {
		_, err := k.credential(context.Background(), "")
		if err == nil {
			k.launches++
			return k.dies == nil || !k.dies(k.launches)
		}
		var trouble *runtime.CredentialWaits
		if !errors.As(LaunchFailure(err), &trouble) {
			t.Fatalf("the controller's credential failed %v, want a wait on GitHub", err)
		}
		now := k.g.clock()
		if since.IsZero() {
			since = now
		}
		if !now.Before(since.Add(emulatedWaitBound)) {
			return false
		}
		k.g.advance(max(emulatedLaunchBackoff<<min(waits-1, 5), trouble.RetryAfter))
	}
}

type launchScenario struct {
	name  string
	setup func(g *fakeAppGitHub)
	dies  func(launch int) bool
	until time.Duration
}

var launchScenarios = []launchScenario{
	{name: "9 relaunches after failures that are not GitHub's", until: 6 * time.Hour,
		dies: func(launch int) bool { return launch <= 9 }},
	{name: "a GitHub read that fails for 2 h, then answers", until: 6 * time.Hour,
		setup: func(g *fakeAppGitHub) {
			g.failWhile(func(at time.Time) bool { return at.Before(launchEvidenceStart.Add(2 * time.Hour)) })
		}},
}

func measureLaunches(t *testing.T, scenario launchScenario, chained func(*fakeAppGitHub, *Manager) (launchChain, runtime.ControllerCredential)) launchRequests {
	t.Helper()
	g, manager := newFakeAppGitHub(t)
	if scenario.setup != nil {
		scenario.setup(g)
	}
	chain, credential := chained(g, manager)
	keeper := &emulatedKeeper{g: g, chain: chain, credential: credential, dies: scenario.dies}
	if !keeper.run(t, launchEvidenceStart.Add(scenario.until)) {
		t.Fatalf("%s: the controller did not run within %s", scenario.name, scenario.until)
	}
	counted := g.requests()
	t.Logf("%s: %s; ran at +%s", scenario.name, counted, g.clock().Sub(launchEvidenceStart))
	return counted
}

func unboundCredential(_ *fakeAppGitHub, manager *Manager) (launchChain, runtime.ControllerCredential) {
	return unboundChain{}, ControllerCredential(manager, servesOneOf(), ghrepo.Renames{}, NewInstalled(), nil, quietBundleLog())
}

func plantedCredential(g *fakeAppGitHub, manager *Manager) (launchChain, runtime.ControllerCredential) {
	chain, credential := unboundCredential(g, manager)
	var plant sync.Once
	return chain, func(ctx context.Context, owner string) (ghconfig.Bundle, error) {
		plant.Do(func() {
			if response, err := g.client.Get(g.url + "/app/installations"); err == nil {
				response.Body.Close()
			}
		})
		return credential(ctx, owner)
	}
}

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

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// This file measures the GitHub requests of a controller's launches. It names nothing LaunchReads
// adds, so the same file runs on a tree without it, where the credential is ControllerCredential.

var launchEvidenceStart = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// fakeAppGitHub is GitHub for one review App installed on acme. Every answer is a 502 while down
// holds. It counts each request by method and path.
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

// requests is every request GitHub was sent. The fake answers no request 304, so each one is charged.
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

// exceeds names each path, and the total, where r sends more than main does.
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

// launchChain is what the keeper tells a controller's credential: LaunchReads where it exists.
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

// emulatedKeeper launches a controller as the supervise machine and the daemon's keeper do. A
// launch whose credential waits on GitHub tries it again after the machine's backoff from 2 s,
// doubling five times (the top of backoff.Wait's jitter, so main's count is a floor), or after the
// wait the credential names where that is longer, until an hour has passed since its first wait;
// then the launch fails. The keeper relaunches a failed controller 1 min after it first sees it
// failed, then on a timer doubling to 30 min. dies says which launches that hold a credential end in
// a failure that is not GitHub's, such as a pod that died. The machine's own relaunches after a
// death, within its launch budget, are left out: the keeper's relaunches stand for them.
type emulatedKeeper struct {
	g          *fakeAppGitHub
	chain      launchChain
	credential runtime.ControllerCredential
	dies       func(launch int) bool
	launches   int
}

// run launches the controller until it runs or until the clock passes until, and reports whether it ran.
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

// launchScenario is one measured path of a controller's launches.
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

// measureLaunches runs a scenario against the credential chained returns and counts GitHub's requests.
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

// plantedCredential is the unbound credential with one more GitHub request at its first launch,
// sent past the Manager so nothing else it holds changes: the control of exceeds.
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

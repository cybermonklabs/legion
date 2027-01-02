package daemon

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const restartGitHubCall = "GET /repos/acme/widgets caller=default_branch"

const callerMark = ".caller-"

type callerTokens struct{ idleRigAppTokens }

func (t callerTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.idleRigAppTokens.Token(ctx, role, owner)
	lease.Token += callerMark + githubrate.CallerOf(ctx)
	return lease, err
}

type countedGitHub struct {
	mu    sync.Mutex
	calls []string
}

func newCountedGitHub(t *testing.T) (*countedGitHub, string) {
	t.Helper()
	upstream, err := url.Parse(startedAgainGitHub(t))
	if err != nil {
		t.Fatal(err)
	}
	g := &countedGitHub{}
	return g, githubtest.Server(t, githubtest.Spec{Record: func(r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		_, caller, marked := strings.Cut(r.Header.Get("Authorization"), callerMark)
		if !marked {
			caller = "unnamed: the request's token came from no Token call"
		}
		g.calls = append(g.calls, r.Method+" "+r.URL.RequestURI()+" caller="+caller)
	}, Handle: httputil.NewSingleHostReverseProxy(upstream).ServeHTTP})
}

func (g *countedGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func (g *countedGitHub) since(n int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls[n:])
}

func (r *pauseDaemonRig) awaitBootSettled(t *testing.T, after int64) int64 {
	t.Helper()
	return awaitDaemonBootSettled(t, r.pool, r.cfg.Project, after)
}

func awaitDaemonBootSettled(t *testing.T, pool *store.Pool, project string, after int64) int64 {
	t.Helper()
	var boot int64
	testwait.Eventually(t, "a boot recorded after the earlier one", func() bool {
		if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from daemon_boot where project = $1`, project).Scan(&boot); err != nil {
			t.Fatalf("read the boot's ID: %v", err)
		}
		return boot > after
	})
	_, booted := (&workflowRuntime{dispatchProject: project}).bootFact(boot)
	want := []string{booted, bootPassEvent(project, boot)}
	slices.Sort(want)
	testwait.Until(t, "the boot fact and the first task roster pass's mark of the boot, each processed", func() ([]string, bool) {
		got := textRows(t, pool, `select event_id from processed_events where source = 'daemon' and event_id = any($1)`, want)
		slices.Sort(got)
		return got, slices.Equal(got, want)
	})
	return boot
}

func (r *pauseDaemonRig) awaitRepositoriesPrepared(t *testing.T, mark int) {
	t.Helper()
	testwait.Eventually(t, "the boot's repository refresh to prepare the repositories its records name", func() bool {
		return len(loggedLines(t, r.logs.String()[mark:], preparedLine)) != 0
	})
}

func TestADaemonRestartMakesNoGitHubCallsBeyondItsCount(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	github, api := newCountedGitHub(t)
	r.o.githubAPI = api
	r.o.workflowTokens = callerTokens{idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}}
	issue := r.issue(1)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	started := r.mark()
	r.boot()
	first := r.awaitBootSettled(t, 0)
	r.awaitRepositoriesPrepared(t, started)
	t.Logf("the first boot %d settled after %d GitHub calls", first, github.count())

	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	before := github.count()
	started = r.mark()
	r.boot()
	second := r.awaitBootSettled(t, first)
	r.awaitRepositoriesPrepared(t, started)
	calls := github.since(before)
	for i, call := range calls {
		t.Logf("GitHub call %d of the second boot: %s", i+1, call)
	}
	t.Logf("the second boot %d made %d GitHub calls from its start to /healthz, its boot fact, its first task roster pass and its repository refresh", second, len(calls))
	if !slices.Equal(calls, []string{restartGitHubCall}) {
		t.Fatalf("the second boot made the GitHub calls %q, want the one read of the default branch, %q", calls, restartGitHubCall)
	}
}

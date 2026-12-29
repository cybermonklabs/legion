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

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const restartGitHubCalls = 2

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

func (r *pauseDaemonRig) awaitBootSettled(t *testing.T, after int64, reads int) int64 {
	t.Helper()
	var boot int64
	testwait.Eventually(t, "a boot recorded after the earlier one", func() bool {
		if err := r.pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from daemon_boot where project = $1`, r.cfg.Project).Scan(&boot); err != nil {
			t.Fatalf("read the boot's ID: %v", err)
		}
		return boot > after
	})
	_, booted := (&workflowRuntime{dispatchProject: r.cfg.Project}).bootFact(boot)
	want := []string{booted, bootPassEvent(r.cfg.Project, boot)}
	slices.Sort(want)
	testwait.Until(t, "the boot fact and the first task roster pass's mark of the boot, each processed", func() ([]string, bool) {
		got := textRows(t, r.pool, `select event_id from processed_events where source = 'daemon' and event_id = any($1)`, want)
		slices.Sort(got)
		return got, slices.Equal(got, want)
	})
	testwait.Eventually(t, "the boot's reads of the pull requests of its issues ended with their summary", func() bool {
		return strings.Count(r.logs.String(), `"msg":"boot_read_summary"`) >= reads
	})
	return boot
}

func TestADaemonRestartMakesNoGitHubCallsBeyondItsCount(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	github, api := newCountedGitHub(t)
	r.o.githubAPI = api
	r.o.workflowTokens = callerTokens{idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}}
	issue := r.issue(1)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.boot()
	first := r.awaitBootSettled(t, 0, 1)
	t.Logf("the first boot %d settled after %d GitHub calls", first, github.count())

	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	before := github.count()
	r.boot()
	second := r.awaitBootSettled(t, first, 2)
	calls := github.since(before)
	for i, call := range calls {
		t.Logf("GitHub call %d of the second boot: %s", i+1, call)
	}
	t.Logf("the second boot %d made %d GitHub calls from its start to /healthz, its boot fact, its first task roster pass and its boot_read_summary", second, len(calls))
	if len(calls) != restartGitHubCalls {
		t.Fatalf("the second boot made %d GitHub calls, want %d: %q", len(calls), restartGitHubCalls, calls)
	}
}

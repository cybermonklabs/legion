package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// repositoryFactsDispatch serves Dispatch's repository-facts route for the test project with the
// facts a test stores, as GitHub's webhooks would have left them.
type repositoryFactsDispatch struct {
	url      string
	asks     atomic.Int32
	mu       sync.Mutex
	branches map[string]map[string]any
	defaults map[string]map[string]any
}

func newRepositoryFactsDispatch(t *testing.T) *repositoryFactsDispatch {
	t.Helper()
	d := &repositoryFactsDispatch{branches: map[string]map[string]any{}, defaults: map[string]map[string]any{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+repositoryCacheTestProject+"/repository-facts" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NO_ROUTE","error":"no route for ` + r.Method + ` ` + r.URL.Path + `"}`))
			return
		}
		d.asks.Add(1)
		query := r.URL.Query()
		answer := map[string]any{"repository": query.Get("repository")}
		d.mu.Lock()
		if branch := query.Get("branch"); branch != "" {
			if fact, ok := d.branches[strings.ToLower(query.Get("repository"))+" "+branch]; ok {
				answer["branch"] = fact
			}
		}
		if fact, ok := d.defaults[query.Get("repository_id")]; ok {
			answer["default_branch"] = fact
		}
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	d.url = server.URL
	return d
}

func (d *repositoryFactsDispatch) pushed(repo, branch, commit, before, delivery string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.branches[repo+" "+branch] = map[string]any{"name": branch, "commit": commit, "before": before, "delivery": delivery,
		"pushed_at": at.UnixMilli(), "received_at": at.UnixMilli()}
}

func (d *repositoryFactsDispatch) defaultBranch(repo, id, branch, previous, delivery string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.defaults[id] = map[string]any{"repository": repo, "repository_id": id, "name": branch, "previous": previous, "delivery": delivery,
		"received_at": at.UnixMilli()}
}

func repositoryCacheDelivery(t *testing.T, delivery string, payload string) *nats.Msg {
	t.Helper()
	envelope := listenerwire.Envelope{
		EventID: "cache-event-" + delivery, Source: "github", SourceEventID: delivery,
		Topic: listenerwire.GitHubRepositoryCacheSubject, DedupeKey: "github." + delivery, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: "GitHub repository cache invalidation", Payload: payload, TraceID: "cache-trace",
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return &nats.Msg{Subject: listenerwire.GitHubRepositoryCacheSubject, Data: data}
}

// repositoryCacheRecoveryRig is one cache, role heads or default branches, of a daemon whose
// Dispatch serves repository facts, with the GitHub that the cache reads.
type repositoryCacheRecoveryRig struct {
	workflow *workflowRuntime
	facts    *repositoryFactsDispatch
	// read is a lookup as a launch makes it; reads counts GitHub's ref or metadata GETs and its
	// contents GETs.
	read  func() string
	reads func() (int, int)
	// move makes GitHub answer the n-th value (0 is the first), and change stores in Dispatch that
	// delivery moved the value from the n-1-th to the n-th, and returns the notice's payload.
	move   func(n int)
	change func(n int, delivery string) string
	values []string
}

func newRepositoryCacheRecoveryRig(t *testing.T, surface string) *repositoryCacheRecoveryRig {
	t.Helper()
	repo := ghrepo.MustParse("acme/widgets")
	facts := newRepositoryFactsDispatch(t)
	r := &repositoryCacheRecoveryRig{facts: facts, workflow: &workflowRuntime{
		dispatch: dispatch.New(facts.url, api.DaemonAPIVersion(), nil), dispatchProject: repositoryCacheTestProject, log: quietLogger(),
	}}
	switch surface {
	case "role":
		const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		heads := []string{mainHead, movedHead, thirdHead}
		r.values = []string{"Rules A.", "Rules B.", "Rules C."}
		github := newRoleFileGitHub(t, map[string]string{
			path + "@" + mainHead: r.values[0], path + "@" + movedHead: r.values[1], path + "@" + thirdHead: r.values[2],
		})
		r.workflow.roleFiles = newTestRoleFiles(github, nil, &bytes.Buffer{})
		r.read = func() string {
			got, err := r.workflow.roleFiles.read(t.Context(), repo, "main", claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			return got.Text
		}
		r.reads = func() (int, int) { return len(github.branchReads()), len(github.contentsReads()) }
		r.move = func(n int) { github.moveBranch("main", heads[n]) }
		r.change = func(n int, delivery string) string {
			facts.pushed("acme/widgets", "main", heads[n], heads[n-1], delivery, time.Now())
			return `{"repository":"acme/widgets","branch":"main"}`
		}
	case "default-branch":
		r.values = []string{"main", "middle", "trunk"}
		github := newRepositoryGitHub(t, r.values[0])
		r.workflow.defaultBranches = newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
		r.read = func() string {
			got, err := r.workflow.defaultBranches.Named(t.Context(), repo)
			if err != nil {
				t.Fatal(err)
			}
			return got.DefaultBranch
		}
		r.reads = func() (int, int) { return int(github.reads.Load()), 0 }
		r.move = func(n int) {
			github.mu.Lock()
			defer github.mu.Unlock()
			github.defaultBranch = r.values[n]
		}
		r.change = func(n int, delivery string) string {
			facts.defaultBranch("acme/widgets", "541", r.values[n], r.values[n-1], delivery, time.Now())
			return `{"repository":"acme/widgets","repository_id":"541"}`
		}
	default:
		t.Fatalf("no cache %q", surface)
	}
	return r
}

// awaitValue reads until the lookup answers want, for at most 10 s, and reports the last answer.
func (r *repositoryCacheRecoveryRig) awaitValue(want string) string {
	var got string
	testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		got = r.read()
		return got == want
	})
	return got
}

// A notice the live subscription missed reaches the daemon from its durable consumer after a
// reconnect, with no later notice. The next lookups must answer the value the notice is about, and
// learning it must read nothing of GitHub but the new commit's role file (INFRA-10369 case 2,
// red-team finding 1).
func TestRepositoryCacheReplayTakesTheValueWithoutAGitHubRead(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"role", "default-branch"} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			r := newRepositoryCacheRecoveryRig(t, surface)
			bus := startRepositoryCacheTestBus(t, r.workflow)
			if got := r.read(); got != r.values[0] {
				t.Fatalf("warm-up = %q, want %q", got, r.values[0])
			}
			warmRefs, warmContents := r.reads()
			bus.cut(t)
			r.move(1)
			sequence := bus.publish(t, repositoryCacheDelivery(t, surface+"-lost", r.change(1, surface+"-lost")))
			bus.restore(t)
			bus.drain(t, sequence)
			got := r.awaitValue(r.values[1])
			refs, contents := r.reads()
			t.Logf("after the replay: %q with %d ref or metadata GETs and %d contents GETs; Dispatch asked %d times",
				got, refs-warmRefs, contents-warmContents, r.facts.asks.Load())
			if got != r.values[1] {
				t.Errorf("the lookup after the replay answers %q, want %q", got, r.values[1])
			}
			if refs != warmRefs || contents-warmContents > 1 {
				t.Errorf("learning the value read GitHub: %d ref or metadata GETs and %d contents GETs, want 0 and at most 1",
					refs-warmRefs, contents-warmContents)
			}
		})
	}
}

// The daemon keeps A; the notice of B is lost; the notice of C arrives while GitHub still answers
// B. The daemon must not keep B (INFRA-10369 case 1).
func TestRepositoryCacheLiveNoticeKeepsNoValueGitHubServesFromBeforeIt(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"role", "default-branch"} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			r := newRepositoryCacheRecoveryRig(t, surface)
			bus := startRepositoryCacheTestBus(t, r.workflow)
			if got := r.read(); got != r.values[0] {
				t.Fatalf("warm-up = %q, want %q", got, r.values[0])
			}
			warmRefs, warmContents := r.reads()
			bus.cut(t)
			r.move(1)
			lost := bus.publish(t, repositoryCacheDelivery(t, surface+"-b", r.change(1, surface+"-b")))
			if err := bus.js.DeleteMsg(repositoryCacheTestStream, lost); err != nil {
				t.Fatal(err)
			}
			bus.restore(t)
			drainRepositoryCacheLiveSubscription(t, bus.subscriber)
			bus.drain(t, bus.publish(t, repositoryCacheDelivery(t, surface+"-c", r.change(2, surface+"-c"))))
			got := r.awaitValue(r.values[2])
			refs, contents := r.reads()
			t.Logf("after the live notice: %q with %d ref or metadata GETs and %d contents GETs; Dispatch asked %d times",
				got, refs-warmRefs, contents-warmContents, r.facts.asks.Load())
			if got != r.values[2] {
				t.Errorf("the lookup after the live notice answers %q while GitHub serves %q, want %q", got, r.values[1], r.values[2])
			}
			if refs-warmRefs > 1 || contents-warmContents > 2 {
				t.Errorf("%d ref or metadata GETs and %d contents GETs, want at most 1 and 2", refs-warmRefs, contents-warmContents)
			}
		})
	}
}

// A Dispatch without the route leaves each notice as it was: a live notice makes the entry due,
// and a replayed one leaves it until its expiry.
func TestRepositoryCacheWithoutDispatchFactsKeepsEachNoticesEffect(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"role", "default-branch"} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			r := newRepositoryCacheRecoveryRig(t, surface)
			r.workflow.dispatchProject = "OLDER"
			bus := startRepositoryCacheTestBus(t, r.workflow)
			if got := r.read(); got != r.values[0] {
				t.Fatalf("warm-up = %q, want %q", got, r.values[0])
			}
			warmRefs, _ := r.reads()
			bus.cut(t)
			r.move(1)
			sequence := bus.publish(t, repositoryCacheDelivery(t, surface+"-replayed", r.change(1, surface+"-replayed")))
			bus.restore(t)
			bus.drain(t, sequence)
			if got := r.read(); got != r.values[0] {
				t.Fatalf("after the replay with no facts: %q, want the kept %q", got, r.values[0])
			}
			bus.drain(t, bus.publish(t, repositoryCacheDelivery(t, surface+"-live", r.change(1, surface+"-live"))))
			if got := r.read(); got != r.values[1] {
				t.Fatalf("after the live notice with no facts: %q, want %q from GitHub", got, r.values[1])
			}
			if refs, _ := r.reads(); refs-warmRefs != 1 {
				t.Fatalf("%d ref or metadata GETs after the warm-up, want the 1 the live notice owes", refs-warmRefs)
			}
		})
	}
}

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The second assignment of the machine-level case: pull request 43 of acme/widgets at its head,
// over its base tip.
const (
	reassignedHead = "a5519e0d00000000000000000000000000000043"
	reassignedBase = "ba5e000000000000000000000000000000000043"
)

// assignedPullsGitHub answers acme/widgets' pull request 42 at assignedHead on assignedBase, and
// 43 at reassignedHead on reassignedBase; every other request is a 404.
func assignedPullsGitHub(t *testing.T) string {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/42":
			fmt.Fprintf(w, `{"number":42,"head":{"sha":%q},"base":{"sha":%q}}`, assignedHead, assignedBase)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/43":
			fmt.Fprintf(w, `{"number":43,"head":{"sha":%q},"base":{"sha":%q}}`, reassignedHead, reassignedBase)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}

// A reviewer whose issue records no pull request of its own is refused at each launch until its
// claim fails, as a reviewer an architect asked for a side review was. Once its tree's architect
// records the assignment, the claim's retry launches it exactly once, at the assigned head over the
// base GitHub answers for that pull request, and its round is sent to that process. A new
// assignment replaces the old: the next round waits for a process started again at the new head.
// The launch and every send read the daemon's own record (workflowRuntime.reviewCommits and
// reviewHead over the store), not a stand-in of it.
func TestAnAssignedReviewerLaunchesOnceAtTheAssignedHead(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	pool := isolatedOutboxPool(t)
	seedAssignedReview(t, pool)
	w := readRuntime(pool, assignedPullsGitHub(t), quietLogger())
	type prepared struct{ base, head string }
	var mu sync.Mutex
	var preparations []prepared
	builder := specs{
		stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits:   w.reviewCommits,
		prepareReview: func(_ context.Context, _ string, _ ghrepo.Repository, _, base, head string) error {
			mu.Lock()
			defer mu.Unlock()
			preparations = append(preparations, prepared{base: base, head: head})
			return nil
		},
		reviewGit: "/usr/bin/git",
	}
	prepares := func() []prepared {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(preparations)
	}

	ctx := context.Background()
	rt, conns := fake.NewRuntime(), fake.NewConns()
	sup := newSupervisor(ctx, nil, "legion", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: builder, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		ReviewHead:     w.reviewHead,
	}
	t.Cleanup(sup.stop)
	token, err := claim.NewToken("legion", "CAPTURE-1", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "CAPTURE-1",
		Issue: "CAPTURE-1", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the reviewer's claim: %v", err)
	}
	conn := fake.NewConn()
	conns.Register(token, conn)
	handle := func(events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			_ = machine.Handle(ctx, ev)
		}
		machine.Wait()
	}
	ready := func() {
		t.Helper()
		generation := machine.Claim().Generation
		handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer",
			SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"})
	}
	assign := func(number int, head string) {
		t.Helper()
		writeRecords(t, pool, assignReview("CAPTURE-1", number, head))
	}

	// Before the architect records an assignment, every launch is refused and the claim fails.
	handle(supervise.RequestSpawn{Claim: token})
	if got := machine.Claim(); got.State != supervise.StateFailed || !strings.Contains(got.LastStartFailure, "no pull request is recorded for CAPTURE-1") {
		t.Fatalf("the reviewer with nothing to review is %s, last refused %q; want failed on the refusal of its launch", got.State, got.LastStartFailure)
	}
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 0 {
		t.Fatalf("the reviewer with nothing to review was launched %d times, want none", len(spawns))
	}

	// The architect assigns pull request 42 at its head, and the failed claim is retried.
	assign(42, assignedHead)
	handle(supervise.RequestAskedRetry{Claim: token, By: supervise.SuspendedByController})
	spawns := rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.ReviewHead != assignedHead || spawns[0].Spec.ReviewBase != assignedBase {
		t.Fatalf("the retried reviewer's launches = %+v, want exactly one, reviewing %s..%s", spawns, assignedBase, assignedHead)
	}
	if got := prepares(); !slices.Equal(got, []prepared{{base: assignedBase, head: assignedHead}}) {
		t.Fatalf("the reviewer's commits were prepared %+v, want once, %s..%s", got, assignedBase, assignedHead)
	}
	ready()
	handle(supervise.RequestDeliver{Claim: token, Task: "review round one", Phase: phase.Reviewing, Generation: 1})
	handle(supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token})
	if sent := conn.Prompts(); len(sent) != 1 || !strings.Contains(sent[0].Message, "review round one") {
		t.Fatalf("the reviewer launched at the assigned head was sent %+v, want round one", sent)
	}

	// A new assignment replaces the old one: the next round waits for a process at its head.
	assign(43, reassignedHead)
	handle(supervise.RequestDeliver{Claim: token, Task: "review round two", Phase: phase.Reviewing, Generation: 1})
	if sent := conn.Prompts(); len(sent) != 1 {
		t.Fatalf("round two reached the process launched at the first assignment's head: %+v", sent)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != reassignedHead || resumes[0].Spec.ReviewBase != reassignedBase {
		t.Fatalf("the reviewer was started again %+v, want once, reviewing %s..%s", resumes, reassignedBase, reassignedHead)
	}
	ready()
	if sent := conn.Prompts(); len(sent) != 2 || !strings.Contains(sent[1].Message, "review round two") {
		t.Fatalf("the reviewer was sent %+v, want round two once its process at the new head is ready", sent)
	}
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 1 {
		t.Fatalf("the reviewer was launched anew %d times, want once in all", len(spawns))
	}
}

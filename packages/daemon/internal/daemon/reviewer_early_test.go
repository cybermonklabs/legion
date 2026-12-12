package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestReviewerStartsBeforePullRequestAndResumesAtRecordedHead(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	pool := isolatedOutboxPool(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"number":86,"head":{"sha":%q},"base":{"sha":%q}}`, head, base)
	}))
	t.Cleanup(github.Close)
	workflow := readRuntime(pool, github.URL, quietLogger())
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{
		stateDir: t.TempDir(), project: "CAPTURE", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		reviewCommits: workflow.reviewCommits,
	}
	ctx := context.Background()
	rt, conns := fake.NewRuntime(), fake.NewConns()
	sup := newSupervisor(ctx, nil, "CAPTURE", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: builder, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(), RefreshGate: supervise.NewRefreshGate(0), ReviewHead: workflow.reviewHead,
	}
	t.Cleanup(sup.stop)
	token, err := claim.NewToken("CAPTURE", "CAPTURE-1", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "CAPTURE", Tree: "CAPTURE-1", Issue: "CAPTURE-1", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	conns.Register(token, conn)
	handle := func(events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		machine.Wait()
	}
	ready := func() {
		t.Helper()
		generation := machine.Claim().Generation
		handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer", SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"})
	}
	handle(supervise.RequestSpawn{Claim: token})
	starts := rt.CallsOf("Spawn")
	if len(starts) != 1 || starts[0].Spec.ReviewHead != "" || starts[0].Spec.ReviewBase != "" {
		t.Fatalf("first launch = %+v, want one launch without review commits", starts)
	}
	ready()
	handle(supervise.RequestDeliver{Claim: token, Task: "early request", Generation: 1})
	handle(supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token})
	if got := conn.Prompts(); len(got) != 1 || !strings.Contains(got[0].Message, "early request") {
		t.Fatalf("early prompts = %+v", got)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: head, State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
	handle(supervise.RequestDeliver{Claim: token, Task: "review the pull request", Phase: phase.Reviewing, Generation: 1})
	if got := conn.Prompts(); len(got) != 1 {
		t.Fatalf("task reached old process: %+v", got)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != head || resumes[0].Spec.ReviewBase != base || resumes[0].Spec.ResumeSessionFile != "/sessions/reviewer.jsonl" {
		t.Fatalf("resumes = %+v, want same session at %s..%s", resumes, base, head)
	}
	ready()
	if got := conn.Prompts(); len(got) != 2 || !strings.Contains(got[1].Message, "review the pull request") {
		t.Fatalf("review prompts = %+v", got)
	}
}

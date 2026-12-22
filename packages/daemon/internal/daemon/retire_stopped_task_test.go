package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A replacement entry in the same phase supersedes an undelivered task. On ready, the
// worker drops the old task; only the current entry's own start prompts the worker.
func TestTheWorkerReceivesOnlyTheCurrentEntryAfterReady(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	const old = "Continue Parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
	seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: old, Given: old}, time.Time{})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	runner := &outbox{
		pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: old,
	}, time.Now())); err != nil {
		t.Fatalf("start the implementer on its phase: %v", err)
	}
	if p := machine.Claim().Pending; p == nil || p.Task != old || p.Entry != 1 {
		t.Fatalf("pending after the start = %+v, want the phase's task held for the worker coming up", p)
	}

	// Move back to implementing on a fresh run, before the worker is ready to take entry 1.
	const next = "Continue Parent. Issue: LEGION-208. Phase: implementing. Rework the implementation."
	seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{
		Entry: 2, Task: next, Given: next, From: phase.Reviewing, MovedBack: true,
	}, time.Time{})

	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if pending, prompts := machine.Claim().Pending, conn.Prompts(); pending != nil || len(prompts) != 0 {
		t.Fatalf("once the worker came up: pending %+v, prompts %+v; want neither: entry 1 no longer stands", pending, prompts)
	}

	// The start of the current entry still reaches the worker.
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 2, Task: next,
	}, time.Now())); err != nil {
		t.Fatalf("run the current entry's start: %v", err)
	}
	testwait.Returns(t, "the current entry's prompt to settle", machine.Wait)
	if prompts := conn.Prompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Message, next) {
		t.Fatalf("prompts = %+v, want the current entry's task alone", prompts)
	}
}

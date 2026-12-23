package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The admission pass's move of a parent into awaiting_children writes a `retire_task` row for the
// worker it stops (workflow's StopForChildren), and the outbox runs it through the claim's
// machine: the task the claim held for the stopped phase, not yet sent, is gone. After the return
// puts the issue back in that phase in the same issue generation, on a new step run and entry —
// where the phase fence the daemon wires holds its new task — the worker that comes up is sent
// nothing of the stopped phase, and only the return's own start reaches it.
func TestTheMovesRetirementLeavesNoTaskOfTheStoppedPhase(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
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
	const stopped = "Continue Parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: stopped,
	}, time.Now())); err != nil {
		t.Fatalf("start the implementer on its phase: %v", err)
	}
	if p := machine.Claim().Pending; p == nil || p.Task != stopped {
		t.Fatalf("pending after the start = %+v, want the phase's task held for the worker coming up", p)
	}

	// The move: the parent waits on its children, and its row retires the stopped phase's task.
	waiting := issue
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: stopped, Reason: "a child is open", Since: time.Now()}
	putOutboxIssue(t, pool, records, waiting)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "retire_task", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1,
	}, time.Now())); err != nil {
		t.Fatalf("run the retirement: %v", err)
	}
	if p := machine.Claim().Pending; p != nil {
		t.Fatalf("pending after the retirement = %+v, want none", p)
	}

	// The return stays in the issue's generation, but opens a new step run and raises entry 2,
	// as ReturnFromChildren does. Merely seeding the unchanged task place opens no run.
	const back = "Continue Parent. Issue: LEGION-208. Phase: implementing. LEGION-208 waited on its children: merge forward."
	returnedAt := time.Now()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, records, issue.Key, issue.Generation, "default")
		_, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{
			Claim: token, StartedAt: returnedAt, Entry: record.RunEntry{Entry: 2, Task: back, Given: back, From: phase.AwaitingChildren, MovedBack: true},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
					Task: "default", Kind: record.PlaceStep, Step: 2, Role: string(claim.RoleImplementer),
					Agent: string(token), Generation: issue.Generation, StartedAt: &returnedAt}
			},
		})
		if err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("open the return's run and entry: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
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
	// A send the ready made would run on the machine's send goroutine: wait for it.
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if pending, sent := machine.Claim().Pending, tasksOf(sup).to(token); pending != nil || len(sent) != 0 {
		t.Fatalf("once the worker came up: pending %+v, published %+v; want neither: the stopped phase's task was retired", pending, sent)
	}

	// The return's own start, on an entry of its own, is what reaches the worker.
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 2, Task: back,
	}, time.Now())); err != nil {
		t.Fatalf("run the return's start: %v", err)
	}
	testwait.Eventually(t, "the return's task to be published to the worker", func() bool { return len(tasksOf(sup).to(token)) > 0 })
	for _, sent := range tasksOf(sup).to(token) {
		if !strings.Contains(sent.Message, "merge forward") || strings.Contains(sent.Message, "a review asked for changes") {
			t.Fatalf("published = %+v, want the return's task alone", tasksOf(sup).to(token))
		}
	}
}

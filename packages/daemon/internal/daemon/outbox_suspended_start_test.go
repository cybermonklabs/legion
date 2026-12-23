package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The one row a start is written as (workflow.StartOrOwe), run with the cap full on a queued
// claim whose session ended and that still holds its phase's task: nothing happens until the
// issue's slot comes, and then that row does the whole start.
//
// A member's start is delivered while its Sandbox launches, and the task is still unconfirmed
// when the tree stops: a person parks it, or the linger closes the tree, and the claim's session
// ends. The claim is queued, keeping its session and that generation and phase's task. The person
// reopens the root — inside the linger, or after the close — and re-admission starts the member
// again (admit's startMidPhaseMembers). Only the row the cap holds may bring such a claim back:
// the member works its phase exactly when the cap says it may, and there is no second row behind
// this one to prompt the same phase again.
//
// The ended session ended the claim's phase task, so the first decision of the claim that row
// brings back retires the task the claim kept (supervise's endRetiresOf and settle), and the start
// row's own task is the one task the worker gets, with the slot.
func TestTheStartRowBringsBackAClaimThatHoldsItsTaskWhenTheSlotComes(t *testing.T) {
	t.Parallel()
	const kept, owedTask = "Continue. Reason: the start the stop interrupted.", "Continue. Reason: the tree came back."
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, "LEGION", issue.Tree)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	// The claim as the daemon holds it when the tree stopped and the re-admission comes: queued,
	// keeping its session and the unconfirmed task of the phase it was working.
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 1, Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl",
		Pending: &supervise.Delivery{ID: "outbox:17", Task: kept, Phase: issue.Phase, Generation: issue.Generation},
	}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}

	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
	}

	// The start as the re-admission writes it, with no slot for the issue: one row, which carries
	// the phase's task and which the outbox holds unclaimable until the slot comes (record.Store's
	// outboxInOrder).
	owed := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Generation: issue.Generation, Phase: issue.Phase, Task: owedTask, ResumeTask: true, NeedsSlot: true}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, owed, clock))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox while the issue holds no slot: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Pending == nil || got.Pending.ID != "outbox:17" {
		t.Fatalf("the claim while the issue holds no slot = %+v, want it still queued holding the task it kept: nothing brings it back before the slot", got)
	}
	if started := runtime.Calls(); len(started) != 0 {
		t.Fatalf("the outbox made %d runtime calls while the issue holds no slot, want none: the start waits for the cap", len(started))
	}
	if left := outboxRows(t, pool); left != 1 {
		t.Fatalf("outbox rows while the issue holds no slot = %d, want the one start waiting for the slot", left)
	}

	// The slot comes: that row brings the claim back, and exactly one task reaches the worker —
	// never the kept one and a second prompt of its own.
	holdSlot(t, pool, issue.Key)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	got := machine.Claim()
	if got.State == supervise.StateQueued {
		t.Fatalf("the claim after the start row = %+v, want it brought back: the row that carries the task is the one that does it", got)
	}
	if len(resumesOf(runtime, token)) != 1 {
		t.Fatalf("the start resumed the kept session %d times, want exactly once", len(resumesOf(runtime, token)))
	}
	if got.Pending == nil || got.Pending.Task != owedTask {
		t.Fatalf("the pending delivery = %+v, want the one task %q, delivered once: the start must not prompt the same phase twice", got.Pending, owedTask)
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows after the start = %d, want none left", left)
	}
}

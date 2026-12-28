package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestTheStatusRepairTakesAChildWhoseRecordNeverLeftTodo(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	stranded := staleStatusIssue(phase.Implementing, "todo", "todo")
	stranded.Key, stranded.Tree, stranded.Parent = "LEGION-209", "LEGION-208", new("LEGION-208")
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "the running root", Phase: phase.Accepting,
		Generation: 1, Status: "needs_review", DispatchStatus: "needs_review", Rank: "U", HandedOver: true})
	putOutboxIssue(t, pool, records, stranded)
	putStatusRepairSlot(t, pool, records, stranded.Key)
	openStatusRepairLifecycle(t, pool, records, "LEGION-208")
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	client := &outboxDispatch{issue: dispatch.Issue{Key: stranded.Key, Status: "todo"}, statusApplied: true}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if _, err := intake.ApplyFact(ctx, pool, "controller", "tick", intake.ControllerTick{}, engine); err != nil {
		t.Fatalf("apply the tick: %v", err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("the tick left %d outbox rows, want the one status row the repair queued for the stranded child", got)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	if len(client.statuses) != 1 || client.statuses[0] != "in_progress" {
		t.Fatalf("Dispatch was written %v, want the in_progress of the child's phase", client.statuses)
	}
	if got := readIssue(t, pool, stranded.Key); got == nil || got.Status != "in_progress" {
		t.Fatalf("the stranded child's record = %+v, want the status of its phase", got)
	}

	if _, err := intake.ApplyFact(ctx, pool, "controller", "tick-2", intake.ControllerTick{}, engine); err != nil {
		t.Fatalf("apply the second tick: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox after the second tick: %v", err)
	}
	if len(client.statuses) != 1 {
		t.Fatalf("Dispatch was written %v, want the one in_progress: it already shows the phase's status", client.statuses)
	}
}

func openStatusRepairLifecycle(t *testing.T, pool *store.Pool, records record.Store, tree string) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, err = records.OpenTreeLifecycle(ctx, tx, project, tree, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", tree, err)
	}
}

func TestTheStatusRepairKeepsQueuingARowTheOutboxWillNotWrite(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	putOutboxIssue(t, pool, records, staleStatusIssue(phase.Implementing, "in_progress", "todo"))
	putStatusRepairSlot(t, pool, records, "LEGION-208")
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	for _, turn := range []string{"tick-1", "tick-2"} {
		if _, err := intake.ApplyFact(ctx, pool, "controller", turn, intake.ControllerTick{}, engine); err != nil {
			t.Fatalf("apply %s: %v", turn, err)
		}
		if got := outboxRows(t, pool); got != 1 {
			t.Fatalf("%s left %d outbox rows, want the one status row the repair queued", turn, got)
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("drain the outbox after %s: %v", turn, err)
		}
		if got := outboxRows(t, pool); got != 0 {
			t.Fatalf("%s left %d outbox rows after the drain, want none", turn, got)
		}
	}

	if len(client.statuses) != 0 {
		t.Fatalf("Dispatch was written %v, want nothing: it already shows the phase's status", client.statuses)
	}
	if got := readIssue(t, pool, "LEGION-208"); got == nil || got.Status != "in_progress" || got.DispatchStatus != "todo" {
		t.Fatalf("the record = %+v, want status in_progress and the stale todo it held for Dispatch", got)
	}
}

func TestTheStatusRepairWritesNothingOverAStatusTheDaemonNeverSaw(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	putOutboxIssue(t, pool, records, staleStatusIssue(phase.Implementing, "in_progress", "todo"))
	putStatusRepairSlot(t, pool, records, "LEGION-208")
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "testing"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if _, err := intake.ApplyFact(ctx, pool, "controller", "tick", intake.ControllerTick{}, engine); err != nil {
		t.Fatalf("apply the tick: %v", err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("the tick left %d outbox rows, want the one status row the repair queued", got)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}

	if len(client.statuses) != 0 {
		t.Fatalf("Dispatch was written %v, want nothing over the move the daemon never saw", client.statuses)
	}
	if client.issue.Status != "testing" {
		t.Fatalf("Dispatch shows %q, want the testing a person moved the issue to", client.issue.Status)
	}
	if got := readIssue(t, pool, "LEGION-208"); got == nil || got.Status != "in_progress" || got.DispatchStatus != "todo" {
		t.Fatalf("the record = %+v, want status in_progress and the todo it held for Dispatch", got)
	}
}

func TestNoOutboxFinishWritesTheRecordsDispatchStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	putOutboxIssue(t, pool, records, staleStatusIssue(phase.Implementing, "todo", "todo"))
	putStatusRepairSlot(t, pool, records, "LEGION-208")
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if _, err := intake.ApplyFact(ctx, pool, "controller", "tick", intake.ControllerTick{}, engine); err != nil {
		t.Fatalf("apply the tick: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}

	if want := []string{"in_progress"}; len(client.statuses) != 1 || client.statuses[0] != want[0] {
		t.Fatalf("Dispatch was written %v, want %v", client.statuses, want)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("outbox rows after the write = %d, want the row finished", got)
	}
	if got := readIssue(t, pool, "LEGION-208"); got == nil || got.Status != "in_progress" || got.DispatchStatus != "todo" {
		t.Fatalf("the record = %+v, want status in_progress and the todo Dispatch last told the daemon", got)
	}
}

func staleStatusIssue(at phase.Phase, status, shown string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "the issue whose status write was lost", Phase: at,
		Generation: 1, Status: status, DispatchStatus: shown, Rank: "U", HandedOver: true, LastDispatchSeq: 1}
}

func putStatusRepairSlot(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: issue, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, err = records.OpenTreeLifecycle(ctx, tx, project, issue, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatalf("seed the slot of %s: %v", issue, err)
	}
}

package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merger's start that waits for its agent, while another merge holds it, keeps the owner's
// sign-off credit it was owed on its task's row (record.WaitedStart.AfterSignOff, D4), so the start
// after the wait carries it, read back from the record in a later transaction as a boot reads it.
// A later retry of that held start, which asks for a fresh session, keeps the start for after the
// wait with no credit: the credit belongs to the one start the sign-off was owed. Its control is a
// carrier that keeps the retry's start whole, credit and all.
func TestAWaitingMergerStartKeepsItsSignOffCredit(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	records := record.NewStore()
	row := func() record.PlanTask {
		t.Helper()
		var task record.PlanTask
		r.transact(func(ctx context.Context, tx pgx.Tx) error {
			stored, err := records.Plan(ctx, tx, issueKey, 7)
			if err != nil {
				return err
			}
			task, _ = stored.TaskOf("a")
			return nil
		})
		return task
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: []string{"implementer", "reviewer"}}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractMerge, record.TaskRunning); err != nil {
			return err
		}
		since := epoch.Add(-time.Minute)
		if err := records.SetStepWait(ctx, tx, issueKey, 7, "a", record.StepWaitAgent, &since); err != nil {
			return err
		}
		return records.KeepWaitedStart(ctx, tx, issueKey, 7, "a", record.WaitedStart{
			StepWaitFrom: "merging", AgentWaitEffect: 3, AfterSignOff: true,
		})
	})
	if kept := row(); !kept.AfterSignOff || kept.StartFresh || kept.StepWait != record.StepWaitAgent {
		t.Fatalf("the merger's start kept for after its wait = %+v, want it waiting for its agent with the sign-off credit", kept.WaitedStart)
	}
	retry := workflow.Owe{Claim: "merger", Role: "merger", Task: "a", Place: 3, Phase: workflow.Merging, Fresh: true}
	r.carry("retry", func(*workflow.State) {}, awaitAgent(r, retry), waitOpens(retry))
	if kept := row(); kept.AfterSignOff || !kept.StartFresh || kept.StepWait != record.StepWaitAgent {
		t.Fatalf("the start the retry held again = %+v, want it fresh and waiting for its agent with no sign-off credit", kept.WaitedStart)
	}
	// An unproved entry uses the same retry path but never grants priority.
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return records.KeepWaitedStart(ctx, tx, issueKey, 7, "a", record.WaitedStart{
			StepWaitFrom: "merging", AgentWaitEffect: 3, SignOffUnproved: "older record is ambiguous",
		})
	})
	if kept := row(); kept.SignOffUnproved != "older record is ambiguous" || kept.AfterSignOff {
		t.Fatalf("the original unproved start = %+v, want its reason without priority", kept.WaitedStart)
	}
	r.carry("retry-unproved", func(*workflow.State) {}, awaitAgent(r, retry), waitOpens(retry))
	if kept := row(); kept.SignOffUnproved != "" || kept.AfterSignOff || !kept.StartFresh || kept.StepWait != record.StepWaitAgent {
		t.Fatalf("the unproved start held again = %+v, want it fresh with no sign-off credit", kept.WaitedStart)
	}
}

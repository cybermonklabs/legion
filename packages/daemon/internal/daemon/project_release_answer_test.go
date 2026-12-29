package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAPhaseOwnerThatCompletesItsTaskIsNotGivenItAgainAtTheBoot(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	delivery := rig.claimOf(worker).Pending.ID
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.awaitClaim(worker, "the turn to take the task", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
	})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the turn's end to retire the task", func(c supervise.Claim) bool {
		return c.Pending == nil && c.State != supervise.StateWorking
	})
	if completed := rig.claimOf(worker).CompletedPhase; completed.Session == "" {
		t.Fatalf("the completed turn recorded %+v, want the session's completion", completed)
	}

	planTask := roleEntryRun(t, rig.pool, podUpdateIssue, worker).Ref.Task().String()
	resume := record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1, Phase: phase.Implementing,
		PlanTask: planTask, Task: task, Entry: silenceEntry, ResumeTask: true, ResendEntry: true, RuleResume: true}
	row := mustOutboxRow(t, podUpdateIssue, resume, rig.clock.Now())
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the boot's level resume: %v", err)
	}
	rig.drain()
	if pending := rig.claimOf(worker).Pending; pending != nil {
		t.Fatalf("after the boot's level resume the owner holds %+v, want nothing: its session completed the assignment", pending)
	}
}

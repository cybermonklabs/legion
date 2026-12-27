package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestATaskThatImplementsNothingCompletesOnItsInputsIndependentPass reads the set the completion
// decision asks over. r implements nothing: its one step tests a, which an agent of its own
// implemented. r is not the plan's merging task — z is — so r leaves through completion. The
// independent pass r needs is over a, the implementation it carries; asked over r itself the
// decision has no author to compare and r could never complete.
//
// What this guards, measured: it goes red when the core's completion walk asks over the task
// itself. It does NOT go red when the engine's finishAttested asks over the task itself, because
// on this route the core completes r first; the engine's choice of set is held by review alone.
func TestATaskThatImplementsNothingCompletesOnItsInputsIndependentPass(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-a", "rev-a"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "r", steps: []string{"tester"}, agents: []claim.Agent{"test-r"},
			needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"},
			needs: []string{"r"}, state: record.TaskWaiting})
	records := record.NewStore()

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := records.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a"); err != nil {
			return err
		}
		return records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleImplementer,
			StepTask: "a", StepPlace: 1, HandoffCommit: "head-a", HandoffRecord: "impl-a-report",
			HandoffVersion: 1, CompletedAt: stepClock})
	})
	aRun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleReviewer)
	aReview := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-a", "a", "")
	aReview.Commit, aReview.HandoffRecord, aReview.Claim, aReview.Entry = "head-a", "review-a", aRun.Claim, aRun.Entry.Entry
	mustTake(t, "a's review", completeRaw(t, f.pool, f.engine, "reviewed-a", aReview))
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: "head-a"}
		if err := records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		if _, err := f.engine.approveAttestation(ctx, tx, s, row); err != nil {
			return err
		}
		return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
	})
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")

	deliverStart(t, f.pool, f.issue.Key, "r", claim.RoleTester)
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "r", claim.RoleTester)
	joined := tasksOf(t, f.pool, f.engine, f.issue.Key)["r"]
	passed := completedBy(t, f.issue.Key, claim.RoleTester, "test-r", "r", "pass")
	passed.Commit, passed.HandoffRecord, passed.Claim, passed.Entry = "head-r", "test-r", run.Claim, run.Entry.Entry
	passed.AttestationRead = &intake.AttestationRead{Task: "r", Position: 1, Entry: passed.Entry,
		Attempt: joined.JoinAttempt, Head: "head-r", Inputs: map[string]string{"a": "head-a"}}
	mustTake(t, "r's test of a", completeRaw(t, f.pool, f.engine, "tested-r", passed))
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "r")

	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	t.Logf("a is %s; r is %s at %+v waiting %q; z is %s", tasks["a"].State, tasks["r"].State, tasks["r"].Place,
		tasks["r"].StepWait, tasks["z"].State)
	if tasks["a"].State != record.TaskDone {
		t.Fatalf("a reads %s, want done: this case reads nothing about r", tasks["a"].State)
	}
	if tasks["r"].State != record.TaskDone {
		t.Errorf("r, which implements nothing and whose input a holds an independent pass, reads %s; want done", tasks["r"].State)
	}
}

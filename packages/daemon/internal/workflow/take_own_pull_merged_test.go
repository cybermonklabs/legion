package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// M merges and waits at its merge's gate for X, its read standing and its owner's sign-off kept; X
// runs its one implementer step; M's own pull request merged to main, X's is open. X's implementer
// completes and X passes, and the step of that report moves M into its merge, which takes the merge
// already made of M's own pull request: no merger of M starts, and the issue waits in verifying.
//
// The step's effects end X's step before M's take (end_step of x, then take_merge of m), and the
// carrier of that end runs the apply's queued starts (Core.endStep): the fault it catches is those
// starts writing the move Save left to M's take before the take claims it, so the apply fails ("the
// step moved the task into its merge place in no move Save left", Core.takeMerge). The core's own
// rule, that the take reads and names the moving task's pull request, is
// core/workflow/take_own_pull_table_test.go's.
func TestAMoveIntoTheMergeAfterTheMovingTasksOwnPullRequestMergedTakesThatMerge(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		// X passed once at head-x before, so the read of M's head can stand for it; a read of X's
		// own head stands too, so X is done at its pass where its own pull request is open.
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "x", "head-x"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "x", "head-x", map[string]string{
			record.HeadReadKey("x"): "head-x", record.ReadInputsKey("x"): record.ReadInputsDigest(map[string]string{})}); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "m", "head-m", map[string]string{"x": "head-x",
			record.HeadReadKey("m"): "head-m", record.ReadInputsKey("m"): record.ReadInputsDigest(map[string]string{"x": "head-x"})}); err != nil {
			return err
		}
		// M's owner signed off at head-m: its step's work stands, and M waits at its merge's gate.
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: "acceptance", StepTask: "m", StepPlace: 2,
			HandoffCommit: "head-m", HandoffRecord: "owner-m", HandoffVersion: 1, Verdict: "pass", CompletedAt: stepClock}); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		if err := record.NewStore().MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock, "head-m"); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	merged := f.pulls["m"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	mustTake(t, "X's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	at, starts := issueAt(t, f.pool, f.issue.Key), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	if at != phase.Verifying || starts != 0 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M (X %+v, M %+v); want verifying and none",
			at, starts, tasks["x"], tasks["m"])
	}
}

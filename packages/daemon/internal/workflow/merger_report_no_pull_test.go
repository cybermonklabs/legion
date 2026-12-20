package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// M merges and waits at its merge's gate for X; X runs its one implementer step; each has its own
// open pull request. X's implementer completes and X passes, so M moves into its merge and its
// merger's start is queued; the outbox runs the start. The record then holds no pull request of
// the issue: neither open, nor merged, nor closed. M's merger reports. M must have a next move after
// that report: the report refused (so the merger's step stays owed), M done or moved out of its
// merge, a wait on M, or a start queued.
//
// It is ProgressProof's cx_mergeAtClosedPull (infra-6532/progress's
// Cores/Workflow/ProgressCloseCx.lean, fact_mergeAtClosedPull): in the Lean copy the merger's
// report is taken and moves nothing, and the merge task stays running at its merge, owed to no one
// and held by no wait. The record here loses the pull requests by a delete after the move into the
// merge; which engine path removes them in production is not what this test decides.
func TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		// X passed once at head-x, and the reads of X's and M's heads stand.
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
		if err := record.NewStore().MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	mustTake(t, "X's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	if at := issueAt(t, f.pool, f.issue.Key); at != phase.Merging || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M (M = %+v); want merging and one",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")), tasksOf(t, f.pool, f.engine, f.issue.Key)["m"])
	}
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		for _, id := range []string{"x", "m"} {
			if err := record.NewStore().DeletePullRequest(t.Context(), tx, f.pulls[id].Repo, f.pulls[id].Number); err != nil {
				return err
			}
		}
		return nil
	})
	if pulls := pullRequestsOf(t, f.pool, f.issue.Key); len(pulls) != 0 {
		t.Fatalf("the record still holds pull requests of the issue: %+v", pulls)
	}
	starts := len(issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindSupervise)))
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
	report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.HandoffRecord = run.Claim, run.Entry.Entry, "merger-report"
	result := applyFactsRaw(t, f.pool, f.engine)("merger-report", report)
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	at := issueAt(t, f.pool, f.issue.Key)
	queued := len(issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindSupervise))) - starts
	t.Logf("after the merger's report: refusal %+v (unspent %t, duplicate %t); issue in %s; M = state %s, place %+v, wait %q; supervise rows queued since the start ran: %d",
		result.Refusal, result.Unspent, result.Duplicate, at, m.State, m.Place, m.StepWait, queued)
	if result.Refusal == nil && at == phase.Merging && m.State == record.TaskRunning && m.StepWait == record.StepWaitNone && queued <= 0 {
		t.Fatalf("the merger's report with no pull request left M running at its merge with no next move: no refusal, no move, "+
			"no wait and no start (M = state %s, place %+v)", m.State, m.Place)
	}
}

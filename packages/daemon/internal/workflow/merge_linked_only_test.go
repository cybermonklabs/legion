package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merging task with no pull request of its own, whose issue links one open pull request to
// merge, ends its merge once that linked pull request merges and a read of the task's branch finds
// nothing main lacks. M merges and waits at its merge's gate for X; X's implementer completes, so M
// moves into its merge and its merger's start runs. The record then holds no pull request of either
// task, and the issue links acme/deploy#6990, open. The merger completes, which finishes nothing
// while #6990 is open; then #6990 merges, which asks the read of M's branch (the workflow core's
// read_branch), and the read's answer, nothing ahead of main, finishes the merge. The issue must
// stand in verifying, its merge taken.
func TestAMergeWithOnlyALinkedPullRequestEndsWhenTheLinkedPullRequestMerges(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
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
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M; want merging and one: this case proves nothing",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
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
	apply := applyFactsRaw(t, f.pool, f.engine)
	linkDeploy(t, f.pool, apply, f.issue.Key, "", 2, "fix/deploy")
	for number, pr := range pullRequestsOf(t, f.pool, f.issue.Key) {
		if !pr.Linked {
			t.Fatalf("the record holds #%d of the issue, not linked (%+v); want M to hold no pull request of its own: this case proves nothing", number, pr)
		}
	}

	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
	report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.HandoffRecord = run.Claim, run.Entry.Entry, "merger-report"
	completed := apply("merger-report", report)
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	t.Logf("at the merger's completion: refusal %+v (unspent %t); issue in %s; M = state %s, place %+v, wait %q",
		completed.Refusal, completed.Unspent, issueAt(t, f.pool, f.issue.Key), m.State, m.Place, m.StepWait)
	mustTake(t, "the merger's completion", completed)
	stillOpen(t, f.pool, f.issue.Key, phase.Merging, "the merger's completion while "+linkedPR+" is open")

	linked := apply("merged-6990", deployMerged)
	answerBranchReadClear(t, f, apply, "m", "head-m", "the merge of "+linkedPR)
	m = tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	got := storedIssue(t, f.pool, f.issue.Key)
	t.Logf("at the linked merge: refusal %+v; issue in %s at %q; M = state %s, place %+v, wait %q",
		linked.Refusal, got.Phase, got.Status, m.State, m.Place, m.StepWait)
	if got.Phase != phase.Verifying {
		t.Fatalf("after the merge of %s, the one pull request M's merge was to merge, the issue stands in %s (M = state %s, place %+v); want verifying, its merge taken",
			linkedPR, got.Phase, m.State, m.Place)
	}
}

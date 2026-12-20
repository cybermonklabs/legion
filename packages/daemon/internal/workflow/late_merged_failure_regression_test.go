package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge after a return must not turn that earlier failure into a recorded current defect.
func TestLateMergedFailureRejoinsThroughEngine(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	pr := f.pulls["c"]
	mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{
		Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
		Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if before["a"].Counts.Pass != 1 || before["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("rejection did not return A and hold C: %+v", before)
	}
	a := f.pulls["a"]
	a.State = record.PullRequestMerged
	seedPR(t, f.pool, a)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `update plan_tasks set state = 'passed' where issue = $1 and generation = 1 and task = 'a'`, f.issue.Key)
		if err == nil && tag.RowsAffected() != 1 {
			t.Fatalf("marked %d A tasks passed, want 1", tag.RowsAffected())
		}
		return err
	})
	mustTake(t, "the late review report", f.complete("c", claim.RoleReviewer, "rev-c", "", "late-review"))
	wantDefects(t, f.pool, f.issue.Key)
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.StepWait != record.StepWaitJoin || c.Counts.Pass != before["c"].Counts.Pass+1 || c.JoinAttempt != before["c"].JoinAttempt+1 {
		t.Fatalf("C after its late report = %+v; want rejoin at the next pass and attempt after %+v", c, before["c"])
	}
}

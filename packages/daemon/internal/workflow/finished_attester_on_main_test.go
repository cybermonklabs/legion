package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements and passed at head-a. B and C test A. B passed with its pass of A at head-a, its join
// holding A at head-a; C runs its test. Z needs B and C, so neither merges. C's tester fails A, so A
// goes back to its implementation and C waits for its attestation. A person then merges B's own pull
// request to main. A's implementer passes A again at head-a1. B's pass of A is now of an old head,
// and B's join holds A at head-a, so A is attested only once B's step runs again: the settle of A's
// pass joins B again, at its step, one pass counted, as it joins C.
//
// The fault it catches is an attester left passed with a stale pass because its own pull request
// merged, so A is never attested and nothing is owed: ProgressProof's FinishedAttesterUncovered on
// main, reached in the Lean copy by the same facts (infra-6532/progress-g2's
// scratch/ReachCheck/FinishedOnMain.lean).
func TestAnAttesterWhoseOwnPullRequestMergedIsJoinedAgainWhenItsInputPassesAgain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "a", Attester: "b",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-b", Verdict: "pass", Report: "test-b-report"})
	})
	mustTake(t, "C's tester failing A", f.complete("c", claim.RoleTester, "test-c", "fail", "c-fails-a", "a"))
	if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("after C failed A: A = %+v, C = %+v; want A back at its implementation and C waiting for its attestation", tasks["a"], tasks["c"])
	}
	merged := f.pulls["b"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	again := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	again.Commit, again.HandoffRecord = "head-a1", "a-again"
	again.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	pr := f.pulls["a"]
	pr.HeadSHA = again.Commit
	seedPR(t, f.pool, pr)
	mustTake(t, "A's implementation again at head-a1", completeRaw(t, f.pool, f.engine, "a-again", again))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	a, b, c := tasks["a"], tasks["b"], tasks["c"]
	t.Logf("A: state=%s passedHead=%q; B: state=%s place=%+v wait=%q pass=%d joinAttempt=%d joined=%v; C: state=%s wait=%q pass=%d joinAttempt=%d",
		a.State, a.PassedHead, b.State, b.Place, b.StepWait, b.Counts.Pass, b.JoinAttempt, b.JoinedInputs, c.State, c.StepWait, c.Counts.Pass, c.JoinAttempt)
	if a.State != record.TaskPassed || a.PassedHead != "head-a1" {
		t.Fatalf("A after its pass at head-a1 = %+v; want it passed at head-a1", a)
	}
	if b.State != record.TaskRunning || b.StepWait != record.StepWaitJoin || b.Counts.Pass != 1 {
		t.Fatalf("B, whose own pull request merged and whose pass of A is of head-a, after A passed at head-a1 = state %s, wait %q, "+
			"pass %d; want it joined again at its step, one pass counted", b.State, b.StepWait, b.Counts.Pass)
	}
}

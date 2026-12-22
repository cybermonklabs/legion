package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements and passed at head-a. M tests A and implements nothing; Z needs M, so M does not
// merge. M's tester fails A before M ever passed, so A goes back to its implementation and M waits
// for its attestation at the passed head "". GitHub then merges M's own pull request as M's own.
// A's implementer passes A again at the same head, head-a, so M's join of A stays current and only
// M's failed row calls for its rejoin. The settle of A's pass finds M ready, its row failed: M is
// joined again, as an attester whose own work is on main is (the settle's waiting branch rejoins it
// as the stale join does): it runs again at its first attesting place
// and waits for its join at the next attempt, one pass counted, its passed head still "" and its
// own pull request still merged, and Z, which needs it, still waits. With M's own pull request
// open, the control, M is joined again the same way.
//
// The fault it catches is the waiting branch's on-main guard: M, on main, moves on past its failed
// row and passes at head "", where no attestation finishes it and, its join current, no stale-join
// rejoin reaches it. A new head of A would hide the fault: the stale-join rejoin, which reads no
// on-main fact, joins M again in the same fact after it passed.
func TestAWaitingAttesterWhoseOwnPullRequestMergedIsJoinedAgainWhenItsInputPassesAgain(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its own pull request merged"
		if !merged {
			name = "its own pull request open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "m", steps: []string{"tester"}, agents: []claim.Agent{"test-m"}, needs: []string{"a"}, attests: []string{"a"},
					state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"m"}, state: record.TaskWaiting})
			mustTake(t, "M's tester failing A", f.complete("m", claim.RoleTester, "test-m", "fail", "m-fails-a", "a"))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskRunning ||
				tasks["m"].StepWait != record.StepWaitAttestation || tasks["m"].PassedHead != "" {
				t.Fatalf("after M failed A: A = %+v, M = %+v; want A back at its implementation and M waiting for its attestation at the passed head \"\"",
					tasks["a"], tasks["m"])
			}
			own := f.pulls["m"]
			if merged {
				mustTake(t, "the merge of M's own pull request", applyFactsRaw(t, f.pool, f.engine)("m-merged",
					intake.PullRequestMerged{Repo: own.Repo, Number: own.Number, MergeSHA: "merge-m", HeadSHA: own.HeadSHA}))
				if pr := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]; pr.State != record.PullRequestMerged || !pr.MergedAsOwn {
					t.Fatalf("M's own pull request after its merge = %+v, want it merged as M's own", pr)
				}
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			if before.State != record.TaskRunning || before.StepWait != record.StepWaitAttestation {
				t.Fatalf("M before A passes again = %+v, want it still waiting for its attestation", before)
			}
			deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
			again := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
			again.Commit, again.HandoffRecord = "head-a", "a-again"
			again.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "A's implementation again at head-a", applyFactsRaw(t, f.pool, f.engine)("a-again", again))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a := tasks["a"]; a.State != record.TaskPassed || a.PassedHead != "head-a" {
				t.Fatalf("A after its pass again at head-a = %+v; want it passed at head-a", a)
			}
			m := tasks["m"]
			if m.State != record.TaskRunning || m.Place != stepPlace(1) || m.StepWait != record.StepWaitJoin ||
				m.Counts.Pass != before.Counts.Pass+1 || m.JoinAttempt != before.JoinAttempt+1 || m.PassedHead != before.PassedHead {
				t.Fatalf("M (%s), after A passed again at head-a: state %s, place %+v, wait %q, pass %d (was %d), join attempt %d (was %d), "+
					"passed head %q (was %q); want it joined again: running at its first attesting place %+v, waiting for its join at the next "+
					"attempt, one pass counted, its passed head unchanged", name, m.State, m.Place, m.StepWait, m.Counts.Pass, before.Counts.Pass,
					m.JoinAttempt, before.JoinAttempt, m.PassedHead, before.PassedHead, stepPlace(1))
			}
			if z := tasks["z"]; z.State != record.TaskWaiting {
				t.Fatalf("Z, which needs M, after A passed again = %+v; want it still waiting: M never passed", z)
			}
			want := record.PullRequestOpen
			if merged {
				want = record.PullRequestMerged
			}
			if after := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]; after.State != want {
				t.Fatalf("M's own pull request after its rejoin = %+v, want it %s still", after, want)
			}
		})
	}
}

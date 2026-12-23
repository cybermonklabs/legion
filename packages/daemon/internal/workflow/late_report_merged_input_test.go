package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A. A maintainer requests changes on C's pull request while A's own pull request is open,
// so A is returned. Then A's own pull request merges, and then C's reviewer reports, late: the review
// already returned A. The late report is taken without recording a defect for that return.
//
// The controls leave A open for the late report, or merge A before the rejection. In the latter
// case the report is current and records a defect. C then waits at the merge gate for its head
// to be read, as it would after a passing review.
func TestALateReportOfAFailureOfMergedWorkIsTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "a merged after its return", merged: true},
		{name: "control: a still open", merged: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].Counts.Pass != 1 || tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("the rejection did not return A once and hold C's wait: %+v", tasks)
			}
			if tc.merged {
				a := f.pulls["a"]
				a.State = record.PullRequestMerged
				seedPR(t, f.pool, a)
			}
			mustTake(t, "C's reviewer's late report", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
			wantDefects(t, f.pool, f.issue.Key)
		})
	}
	t.Run("late failure stays on the ended review after reload", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		f.useMergedFailureHead()
		pr := f.pulls["c"]
		apply := applyFactsRaw(t, f.pool, f.engine)
		mustTake(t, "the rejection returns A", apply("rejection", intake.PullRequestReview{
			Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: mergedFailureHead,
			HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
		f.completionHead = ""
		mustTake(t, "A passes at its original head", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-fixed"))
		f.completionHead = mergedFailureHead
		a := f.pulls["a"]
		a.State = record.PullRequestMerged
		seedPR(t, f.pool, a)
		before := committedCoreState(t, f.pool, f.engine, f.issue.Key)
		beforeC := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
		if beforeC.Place != stepPlace(1) || beforeC.StepWait != record.StepWaitAttestation {
			t.Fatalf("before the late report C is %+v, want the ended review's attestation wait", beforeC)
		}
		mustTake(t, "the ended reviewer names A", f.complete("c", claim.RoleReviewer, "rev-c", "", "late-review", "a"))
		wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: mergedFailureHead,
			text: "Step 1 (reviewer) of task c of LEGION-208 failed task a, whose work is already on main, so no return can take it back. Its report (record late-review): done"})
		reloaded := committedCoreState(t, f.pool, f.engine, f.issue.Key)
		if !slices.Equal(before.Evidence, reloaded.Evidence) {
			t.Fatalf("late report changed stored attestation evidence: before %+v, after %+v", before.Evidence, reloaded.Evidence)
		}
		settled, effects := coreworkflow.Step(reloaded, coreworkflow.NewSettle(reloaded.MovedAt+1))
		var checked bool
		for _, c := range settled.Tasks {
			if c.ID == "c" {
				checked = true
				if c.At != 1 || c.Wait != coreworkflow.WaitJoin || c.Pass != int64(beforeC.Counts.Pass)+1 ||
					c.JoinAttempt != int64(beforeC.JoinAttempt)+1 {
					t.Fatalf("the reloaded late report left C at %+v; want one rejoin after %+v, effects %+v", c, beforeC, effects)
				}
			}
		}
		if !checked {
			t.Fatal("C disappeared after the late report")
		}
		for _, effect := range effects {
			if effect.Kind == coreworkflow.EffectJoin || effect.Kind == coreworkflow.EffectOweTask {
				t.Fatalf("settling the reloaded late report duplicated work: %+v", effect)
			}
		}
	})
	t.Run("control: current report of merged work", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		f.useMergedFailureHead()
		a := f.pulls["a"]
		a.State = record.PullRequestMerged
		seedPR(t, f.pool, a)
		pr := f.pulls["c"]
		mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
			State: "changes_requested", CommitID: mergedFailureHead, HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
		fact := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
		fact.Commit, fact.HandoffRecord, fact.Summary = mergedFailureHead, "review-report", "done "
		fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
		mustTake(t, "C's current review with a trailing space", completeRaw(t, f.pool, f.engine, fact.HandoffRecord, fact))
		wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: mergedFailureHead,
			text: "Step 1 (reviewer) of task c of LEGION-208 failed task a, whose work is already on main, so no return can take it back. " +
				"Its report (record review-report): done"})
		if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
			c.StepWait != record.StepWaitAttestation || c.Counts.Pass != 0 {
			t.Fatalf("C after its current reviewer's report = %+v, want it held at the merge's gate at its review step, as a pass holds it", c)
		}
		read, asked := f.queuedRead("c")
		if !asked {
			t.Fatal("the merge's gate holds C with no read of its head asked")
		}
		// The ancestry reply reloads C's report and attestation in a new transaction.
		f.answerRead(read, mergedFailureHead, map[string]string{"a": "head-a"},
			map[string]string{"a": "head-a", "head:c": mergedFailureHead})
		if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.Place == stepPlace(1) ||
			c.StepWait != record.StepWaitNone || c.Counts.Pass != 0 {
			t.Fatalf("C after its ancestry read = %+v, want it to leave review without restarting it", c)
		}
	})
	t.Run("plan role without a handoff record reloads before the merge", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"checker"}, agents: []claim.Agent{"check-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		f.useMergedFailureHead()
		a := f.pulls["a"]
		a.State = record.PullRequestMerged
		seedPR(t, f.pool, a)
		mustTake(t, "C's failed checker completion without a handoff", f.complete("c", "checker", "check-c", "fail", "", "a"))
		if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.Place != stepPlace(1) ||
			c.StepWait != record.StepWaitAttestation || c.Counts.Pass != 0 {
			t.Fatalf("C after its checker failure = %+v, want it at the merge gate without a rejoin", c)
		}
		read, asked := f.queuedRead("c")
		if !asked {
			t.Fatal("the merge gate did not ask for an ancestry read")
		}
		f.answerRead(read, mergedFailureHead, map[string]string{"a": "head-a"},
			map[string]string{"a": "head-a", "head:c": mergedFailureHead})
		if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.Place == stepPlace(1) ||
			c.StepWait != record.StepWaitNone || c.Counts.Pass != 0 {
			t.Fatalf("C after its ancestry read = %+v, want it to leave the checker without restarting it", c)
		}
	})
}

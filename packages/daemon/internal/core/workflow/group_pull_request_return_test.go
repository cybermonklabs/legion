package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The task's own pull-request event decides a group of joined steps that no report decided, and on
// an attesting plan its failure returns the input it failed (R25: "When one of them failed, Legion
// returns the task once, after each of them reported on that head, to the earliest step that the
// reports name (R7), and the return carries every report"). Task c of the attesting plan stands at
// its group of a reviewer and a tester, joined; the tester attests inputs a and b, the reviewer
// attests nothing. The reviewer reports its approval of c1, which GitHub reports clean, and the
// group takes it. A pull-request event then records a push on its way from c1, and the tester
// fails a at c1: every member has reported and one failed, but code is on its way from the
// reviewer's approved head, so the group waits (settleGroup, onItsWay) and nothing returns. The
// next pull-request event brings the pull request still at c1 with no push on its way: the group
// decides, a goes back to its last implementation step, running, its pass raised, the start owed
// there carrying the failure and every member's report, and c is held for attestation.
//
// The faults it catches are a pull-request event that does not settle the group its task stands
// at (settleGroup dropped from pullRequestEvent's grouped branch), under which the failure waits
// with a passed; and a group's return that skips its attestation gate (returnGroupAttested), under
// which c's own return reads the inputs failed at the group's first member, the reviewer, finds
// none, and runs c's group again with a's work standing.
func TestAPullRequestEventThatDecidesAGroupReturnsTheInputItsFailureFailed(t *testing.T) {
	t.Parallel()
	start := with(attesting(), func(s *State) {
		s.PullRequest.MergeState = MergeStateClean
		changeTask(t, s, "c", func(c *Task) {
			c.Line = []LineStep{
				{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Type: TypeReview},
				{Phase: Testing, Role: Tester, Claim: cTester, Attests: true, Together: true},
			}
			// The reviewer reports first and reads no input, so c's join must already hold the
			// inputs' passed heads: a join behind them would send c to read them again
			// (settleAttestations) before its tester reports.
			c.JoinedHead, c.JoinedInputs = "c1", slices.Clone(bothInputs)
		})
		s.Runs = []Run{s.Runs[0], s.Runs[1],
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true},
			{Task: "c", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		}
		s.OpenRuns = []OpenRun{
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Generation: 3},
			{Task: "c", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
		}
		s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Decision: ReviewDecision{State: DecisionApproved, Head: "c1"}}}
	})

	review := Report{Key: "c-review", Claim: cReviewer, Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1, Commit: "c1",
		Summary: "reviewed", Body: reviewBody, Record: "rec-c-review", Version: 1, Session: "s-reviewer"}
	reviewed, effects := Step(start, NewReport(200, review))
	if c := taskIn(t, reviewed, "c"); c.State != TaskRunning || c.At != 1 || !slices.Equal(c.GroupTaken, []int64{1}) {
		t.Fatalf("c after its reviewer's approval of c1 = %+v (effects %s), want it running at its group with the reviewer's report taken", c, encoded(effects))
	}

	pushed := reviewed.PullRequest
	pushed.Pushes = []Push{{Before: "c1", SHA: "c2"}}
	onItsWay, effects := Step(reviewed, NewPullRequest(300, PullRequestEvent{Task: "c", Own: true, PullRequest: pushed}))
	if c := taskIn(t, onItsWay, "c"); c.State != TaskRunning || c.At != 1 || !slices.Equal(c.GroupTaken, []int64{1}) {
		t.Fatalf("c after a push on its way from c1 = %+v (effects %s), want it running at its group: its tester has not reported", c, encoded(effects))
	}

	fail := cReport(func(r *Report) {
		cFail(r)
		r.FailedTasks = []string{"a"}
		r.Read.Position = 2
	})
	failed, effects := Step(onItsWay, NewReport(400, fail))
	if c := taskIn(t, failed, "c"); c.State != TaskRunning || c.Wait != "" || !slices.Equal(c.GroupTaken, []int64{1, 2}) {
		t.Fatalf("c after its tester failed a = %+v (effects %s), want it running at its group with both reports taken: code is on its way from the approved head", c, encoded(effects))
	}
	if a := taskIn(t, failed, "a"); a.State != TaskPassed || a.Pass != 0 {
		t.Fatalf("input a after the tester failed it = %+v (effects %s), want it passed still: no report decided the group", a, encoded(effects))
	}

	cleared := failed.PullRequest
	cleared.Pushes = nil
	after, effects := Step(failed, NewPullRequest(500, PullRequestEvent{Task: "c", Own: true, PullRequest: cleared}))
	if a := taskIn(t, after, "a"); a.State != TaskRunning || a.At != 1 || a.Pass != 1 {
		t.Fatalf("input a after the pull request settled at c1 = %+v (effects %s), want it running at its implementation step, pass 1", a, encoded(effects))
	}
	if b := taskIn(t, after, "b"); b.State != TaskPassed {
		t.Fatalf("input b after the tester failed a alone = %+v, want it passed still", b)
	}
	if c := taskIn(t, after, "c"); c.State != TaskRunning || c.Wait != WaitAttestation || c.GroupTaken != nil {
		t.Fatalf("c after its group decided = %+v (effects %s), want it held for attestation with its group's reports released", c, encoded(effects))
	}
	why := FailedInput{Task: "c", Place: 2, Input: "a", Head: "a1"}
	var owed []Owe
	for _, f := range effects {
		if (f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent) && f.Owe.Task == "a" && f.Owe.Place == 1 {
			owed = append(owed, f.Owe)
		}
	}
	if len(owed) != 1 {
		t.Fatalf("the decision owes a's implementer %d starts (effects %s), want one", len(owed), encoded(effects))
	}
	impl := owed[0]
	var carried []int64
	for _, g := range impl.GroupReports {
		carried = append(carried, g.Place)
	}
	if impl.Role != Implementer || !impl.MovedBack || !reflect.DeepEqual(impl.Failed, why) || !slices.Equal(carried, []int64{1, 2}) {
		t.Fatalf("a's implementer's start is %+v, want it moved back, failed %+v, carrying the reports of places 1 and 2 (effects %s)", impl, why, encoded(effects))
	}
}

package workflow

import "testing"

// A group returns its task once, to the earliest step its members' reports on the group's head
// name (R25), whatever a report of another head named. Task a stands at its group of a checker and
// a critic, joined, after its planner and implementer. The critic fails at head h1; a push moves
// the pull request to h2; the checker fails at h2. The critic's report is of another head than the
// group's, so the critic runs again at h2, and so does the checker, whose failure the group keeps
// one step to return to for beside the critic's (GroupReturnTo). The critic passes at h2 and the
// checker fails at h2 again: the task returns once, to the step the checker's failure at h2 names,
// its implementer where it names none.
//
// The faults it catches are a group that keeps the step the critic's stale failure named, under
// which the first case returns to the planner, and a group that drops every step a failure named
// with the stale one, under which the second case returns to the implementer.
func TestAGroupReturnsToTheStepItsReportsOnTheGroupsHeadName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// critic and checker are the step each one's failure names to return to, 0 for none.
		critic, checker int64
		// want is the place the task returns to.
		want int64
	}{
		{name: "the stale failure named the planner", critic: 1, checker: 0, want: 2},
		{name: "the failure on the group's head named the planner", critic: 0, checker: 1, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const checker, checkerClaim = "checker", "LEG-7/checker"
			start := State{
				Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
				PullRequest: PullRequest{State: PullRequestOpen, Head: "h1", Number: 12, Task: "a"},
				MovedAt:     100,
				Tasks: []Task{{ID: "a", Line: []LineStep{
					{Phase: Planning, Role: Planner, Claim: "LEG-7/planner", Type: TypePlanning},
					{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
					{Phase: StepPhase, Role: checker, Claim: checkerClaim, Type: TypeReview},
					{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview, Together: true},
				}, At: 3, State: TaskRunning, PullState: PullRequestOpen, PullHead: "h1"}},
				Runs: []Run{
					{Task: "a", Place: 3, Role: checker, Claim: checkerClaim, Entry: 1, Given: true},
					{Task: "a", Place: 4, Role: trCritic, Claim: trClaim, Entry: 1, Given: true},
				},
				OpenRuns: []OpenRun{
					{Task: "a", Place: 3, Role: checker, Claim: checkerClaim, Entry: 1, Generation: 3},
					{Task: "a", Place: 4, Role: trCritic, Claim: trClaim, Entry: 1, Generation: 3},
				},
			}
			report := func(key, role, claim, head, verdict string, entry, returnTo int64) Report {
				return Report{Key: key, Claim: claim, Role: role, Task: "a", Generation: 3, Serving: 3, Entry: entry, Commit: head,
					Verdict: verdict, Summary: "reports " + verdict, ReturnTo: returnTo}
			}
			s, effects := Step(start, NewReport(200, report("critic-h1", trCritic, trClaim, "h1", VerdictFail, 1, tc.critic)))
			if a := s.Tasks[0]; a.At != 3 || a.State != TaskRunning {
				t.Fatalf("a after its critic's failure at h1 = %+v (effects %s), want it at its group: the checker has not reported", a, encoded(effects))
			}
			pushed := s.PullRequest
			pushed.Head = "h2"
			s, effects = Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Own: true, PullRequest: pushed}))
			if a := s.Tasks[0]; a.At != 3 || a.State != TaskRunning {
				t.Fatalf("a after the push to h2 = %+v (effects %s), want it at its group", a, encoded(effects))
			}
			s, effects = Step(s, NewReport(400, report("checker-h2", checker, checkerClaim, "h2", VerdictFail, 1, tc.checker)))
			if a := s.Tasks[0]; a.At != 3 || a.Pass != 0 || a.GroupTaken != nil || a.GroupReturnTo != 0 {
				t.Fatalf("a after its checker's failure at h2 = %+v (effects %s), want it at its group with no report taken: its critic and its checker run again at h2", a, encoded(effects))
			}
			s, effects = Step(s, NewReport(500, report("critic-h2", trCritic, trClaim, "h2", VerdictPass, 2, 0)))
			if a := s.Tasks[0]; a.At != 3 || a.Pass != 0 {
				t.Fatalf("a after its critic's pass at h2 = %+v (effects %s), want it at its group: its checker reports again at h2", a, encoded(effects))
			}
			s, effects = Step(s, NewReport(600, report("checker-h2-again", checker, checkerClaim, "h2", VerdictFail, 2, tc.checker)))
			if a := s.Tasks[0]; a.At != tc.want || a.Pass != 1 {
				t.Fatalf("a after its checker's failure at h2 again = %+v (effects %s), want it returned once to place %d", a, encoded(effects), tc.want)
			}
		})
	}
}

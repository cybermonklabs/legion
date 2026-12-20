package workflow

import "testing"

// Each member of a group keeps the step its own failure named to return to. Task a stands at its
// group of a checker and a critic, joined, after its planner and implementer. The critic fails at
// head h1 naming the planner; a push moves the pull request to h2; the checker fails at h2 naming the
// planner too. The critic's report is of another head than the group's, so the critic runs again at
// h2, and its pass there leaves the checker's failure the one failure: the task returns once, to the
// planner the checker named.
//
// The fault it catches is a group that keeps one earliest target for all its reports, under which
// taking back the critic's stale failure takes back the target the checker named on the group's own
// head, and the task returns to its implementer, the step a failure that names none goes back to.
func TestAGroupKeepsEachMembersOwnReturnTarget(t *testing.T) {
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
	fail := func(key, role, claim, head string, entry int64) Report {
		return Report{Key: key, Claim: claim, Role: role, Task: "a", Generation: 3, Serving: 3, Entry: entry, Commit: head,
			Verdict: VerdictFail, Summary: "fails", ReturnTo: 1}
	}
	s, effects := Step(start, NewReport(200, fail("critic-h1", trCritic, trClaim, "h1", 1)))
	if a := s.Tasks[0]; a.At != 3 || a.State != TaskRunning {
		t.Fatalf("a after its critic's failure at h1 = %+v (effects %s), want it at its group: the checker has not reported", a, encoded(effects))
	}
	pushed := s.PullRequest
	pushed.Head = "h2"
	s, effects = Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Own: true, PullRequest: pushed}))
	if a := s.Tasks[0]; a.At != 3 || a.State != TaskRunning {
		t.Fatalf("a after the push to h2 = %+v (effects %s), want it at its group", a, encoded(effects))
	}
	s, effects = Step(s, NewReport(400, fail("checker-h2", checker, checkerClaim, "h2", 1)))
	if a := s.Tasks[0]; a.At != 3 || a.Pass != 0 {
		t.Fatalf("a after its checker's failure at h2 = %+v (effects %s), want it at its group, its critic running again at h2", a, encoded(effects))
	}
	pass := Report{Key: "critic-h2", Claim: trClaim, Role: trCritic, Task: "a", Generation: 3, Serving: 3, Entry: 2, Commit: "h2",
		Verdict: VerdictPass, Summary: "passes"}
	s, effects = Step(s, NewReport(500, pass))
	if a := s.Tasks[0]; a.At != 1 || a.Pass != 1 {
		t.Fatalf("a after its critic's pass at h2 = %+v (effects %s), want it returned once to its planner, the step its checker's failure at h2 named", a, encoded(effects))
	}
}

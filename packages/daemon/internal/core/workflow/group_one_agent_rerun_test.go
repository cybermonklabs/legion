package workflow

import (
	"slices"
	"testing"
)

// Two joined steps of one agent take turns (R25: "a step whose agent does another step starts at
// that head when its agent is free"), also when both run again. Task a stands at its group of a
// checker and a critic joined, both of agent k; both reported at h1, and the group took both
// reports; a push moves the pull request to h2. Both reports are of another head, so both run
// again on h2: one of them starts at once, or at the agent-available fact after it, and the other
// waits for it in the agent queue.
//
// The fault it catches is a member waiting in the agent queue that holds the agent through the
// open run of its report on the earlier head (a member's run stands while its group runs): each
// rerun member then waits for the other, and neither ever starts.
func TestTwoRerunMembersOfOneAgentTakeTurns(t *testing.T) {
	t.Parallel()
	const checker, checkerClaim = "checker", "LEG-7/checker"
	s := State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h1", Number: 12, Task: "a"},
		MovedAt:     100,
		Tasks: []Task{{ID: "a", Line: []LineStep{
			{Phase: Planning, Role: Planner, Claim: "LEG-7/planner", Type: TypePlanning},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
			{Phase: StepPhase, Role: checker, Claim: checkerClaim, Agent: "k", Type: TypeReview},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim, Agent: "k", Type: TypeReview, Together: true},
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
	report := func(key, role, claim string) Report {
		return Report{Key: key, Claim: claim, Role: role, Task: "a", Generation: 3, Serving: 3, Entry: 1, Commit: "h1",
			Verdict: VerdictPass, Summary: "passes"}
	}
	s, effects := Step(s, NewReport(200, report("checker-h1", checker, checkerClaim)))
	s, effects = Step(s, NewReport(210, report("critic-h1", trCritic, trClaim)))
	if a := s.Tasks[0]; a.At != 3 || !slices.Equal(a.GroupTaken, []int64{3, 4}) {
		t.Fatalf("a after both reports at h1 = %+v (effects %s), want it at its group with both reports taken", a, encoded(effects))
	}
	pushed := s.PullRequest
	pushed.Head = "h2"
	s, effects = Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Own: true, PullRequest: pushed}))
	owed := func(effects []Effect) []int64 {
		var places []int64
		for _, f := range effects {
			if f.Kind == EffectOweTask {
				places = append(places, f.Owe.Place)
			}
		}
		return places
	}
	started := owed(effects)
	if len(started) == 0 {
		var avail []Effect
		s, avail = Step(s, NewAgentAvailable(400, s.Generation))
		started = owed(avail)
		effects = append(effects, avail...)
	}
	if len(started) != 1 || len(s.AgentWaiters) != 1 {
		t.Fatalf("after the push to h2 and an agent-available fact, the members started %v and %d wait (effects %s); want one started and the other waiting for it",
			started, len(s.AgentWaiters), encoded(effects))
	}
}

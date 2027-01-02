package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
)

func siblingTesterTask(id, joined string) Task {
	return Task{ID: id, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "q", Attests: true}}, At: 1,
		State: TaskRunning, Needs: []string{"w"}, JoinedHead: joined, JoinedInputs: []Input{{Key: "w", Head: "hw"}},
		JoinAttempt: 1}
}

func siblingTestersStart() State {
	return State{Issue: "L-7", Tree: "L-7", Generation: 3, Owner: "L-7/architect", Attests: true, MovedAt: 100,
		RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "w", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}, At: 1,
				State: TaskPassed, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}},
				PullState: PullRequestOpen, PullHead: "hw"},
			siblingTesterTask("t", "jt"), siblingTesterTask("v", "jv"),
			{ID: "m", Line: []LineStep{{Phase: Merging, Role: Merger, Claim: "merger"}}, Needs: []string{"t", "v"}},
		},
		Runs: []Run{{Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "t", Place: 1, Role: Tester, Claim: "q", Entry: 2, Given: true},
			{Task: "v", Place: 1, Role: Tester, Claim: "q", Entry: 3, Given: true}},
		OpenRuns: []OpenRun{{Generation: 3, Task: "t", Place: 1, Role: Tester, Claim: "q", Entry: 2},
			{Generation: 3, Task: "v", Place: 1, Role: Tester, Claim: "q", Entry: 3}},
	}
}

func siblingTesterReport(id string, entry int64, commit string) Report {
	return Report{Key: id + "-1", Claim: "q", Role: Tester, Task: id, Generation: 3, Serving: 3, Entry: entry,
		Commit: commit, Verdict: VerdictPass, Summary: "tested", Body: "{}", Record: "rec-" + id, Version: 1,
		Session: "s-" + id}
}

func siblingTestersClose(s State, at core.Time) State {
	s, _ = Step(s, NewSettle(at))
	s, _ = Step(s, NewAgentAvailable(at, s.Generation))
	return s
}

func TestSiblingTestersFinish(t *testing.T) {
	t.Parallel()
	s, _ := Step(siblingTestersStart(), NewReport(200, siblingTesterReport("t", 2, "rt")))
	s = siblingTestersClose(s, 210)
	s, _ = Step(s, NewReport(220, siblingTesterReport("v", 3, "r")))
	s = siblingTestersClose(s, 230)
	for _, i := range []int{1, 2} {
		if s.Tasks[i].State != TaskDone {
			t.Errorf("the close after both reports left %s %s; want it done: a tester holds no sibling's head", s.Tasks[i].ID,
				s.Tasks[i].State)
		}
	}
	if !inputsDone(s.Tasks, s.Tasks[3]) {
		t.Errorf("m's needs are not done after the close; want its start ready")
	}
}

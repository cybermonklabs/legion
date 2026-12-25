package workflow

import "testing"

func TestTwoMovedHeadsDoNotStartAgainstAReturnedInput(t *testing.T) {
	s := pullHeadMoved()
	s.Tasks = append(s.Tasks, Task{ID: "b", Line: []LineStep{pullHeadImpl()}, At: 1, State: TaskPassed,
		Needs: []string{"a"}, PassedHead: "b1", JoinedHead: "b1", PullState: PullRequestOpen, PullHead: "b2",
		JoinedInputs: []Input{{Key: "a", Head: "h1"}, {Key: "head:b", Head: "b1"}}})
	s.Runs = append(s.Runs, Run{Task: "b", Place: 1, Role: Implementer, Claim: "b-i", Entry: 1, Given: true, Phase: Implementing})
	s.Tasks = append(s.Tasks, Task{ID: "v", State: TaskVerifying})
	s, _ = Step(s, NewSettle(300))
	if s.Tasks[0].Wait != WaitVerifying || s.Tasks[1].Wait != WaitVerifying {
		t.Fatalf("fixture did not hold both tasks while verification was active: %q, %q", s.Tasks[0].Wait, s.Tasks[1].Wait)
	}
	s.Tasks[2].State = TaskDone
	s, effects := Step(s, NewSettle(400))
	if s.Tasks[0].State != TaskRunning || s.Tasks[0].Pass != 1 {
		t.Fatalf("input a was not returned after verification: state=%s pass=%d", s.Tasks[0].State, s.Tasks[0].Pass)
	}
	if b := s.Tasks[1]; b.Wait != WaitJoin || !pullHeadJoins(effects, "b") || pullHeadOwes(s, "b", 1, Implementer) {
		t.Errorf("dependent b returned with wait=%q and owe=%t after a resumed running; want its join, not an owed start",
			b.Wait, pullHeadOwes(s, "b", 1, Implementer))
	}
}

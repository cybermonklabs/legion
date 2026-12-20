package workflow

import (
	"slices"
	"testing"
)

// An input that passed its steps at no commit, such as a planner's pass with no pull request,
// finished with no work to join: joinInputs counts it ready and takes no head of it, so t's join
// takes the other inputs' heads (z's, which t reads through the planner a), or none. An input that
// has not passed its steps still holds the join back, and an input that passed at its head is
// taken as before.
//
// Planted control: joinInputs refusing an input at an empty passed head, as the rule before it
// did, fails the first two rows.
func TestAJoinTakesNoHeadOfAnInputThatPassedAtNoCommit(t *testing.T) {
	planner := func(state TaskState, head string, needs ...string) Task {
		return Task{ID: "a", Line: []LineStep{{Phase: Planning, Role: Planner, Claim: cPlanner, Type: TypePlanning}}, At: 1,
			State: state, Needs: needs, PassedHead: head, JoinedHead: head}
	}
	attester := Task{ID: "t", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true, Type: TypeTesting}},
		At: 1, State: TaskRunning, Wait: WaitJoin, Needs: []string{"a"}, JoinAttempt: 1}
	z := doneInput("z", cImplA, "z1")
	for _, tc := range []struct {
		name  string
		tasks []Task
		want  []Input
		ready bool
	}{
		{name: "a is t's only input", tasks: []Task{planner(TaskPassed, ""), attester}, ready: true},
		{name: "a needs z, done at z1", tasks: []Task{z, planner(TaskPassed, "", "z"), attester}, want: []Input{{Key: "z", Head: "z1"}}, ready: true},
		{name: "control: a passed at a1", tasks: []Task{z, planner(TaskPassed, "a1", "z"), attester},
			want: []Input{{Key: "a", Head: "a1"}, {Key: "z", Head: "z1"}}, ready: true},
		{name: "control: a still runs", tasks: []Task{z, planner(TaskRunning, "", "z"), attester}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ready := joinInputs(tc.tasks, attester)
			if ready != tc.ready || !slices.Equal(got, tc.want) {
				t.Fatalf("joinInputs of t = %v, ready %t; want %v, ready %t", got, ready, tc.want, tc.ready)
			}
		})
	}
}

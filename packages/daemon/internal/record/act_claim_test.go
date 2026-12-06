package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// An act runs on the claim its agent's token ends in (ActClaim), never on its agent's name alone.
// With the names NameAgents gives tasks a and b, each `implementer reviewer acceptance:owner`, a's
// implementer and reviewer are named for their roles and b's have no name: a's and b's
// implementers run on the implementer's one claim, and so do both tasks' retros, their reviewers on
// the reviewer's, and both merges on the merger's. The step of k, an agent of a key, runs on k's own
// claim. The owner's acceptance runs on no worker's claim. An act read where it waits (PlaceClaim,
// from its plan step) and where it runs (RunningStep.Claim, from a read of the issue's running
// steps, stepOfRow) is keyed alike.
//
// The fault it catches is the act keyed by its agent's name (its control: RunningStep.Claim
// answering the agent's name, and none where the agent has no name), under which b's implementer,
// b's reviewer and b's retro run on no claim, apart from a's.
func TestAnActRunsOnTheClaimItsAgentsTokenEndsInNeverItsAgentsNameAlone(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	roles := plan.BuiltinRoles()
	var steps []PlanStep
	for _, task := range []string{"a", "b"} {
		for i, role := range []string{"implementer", "reviewer", "acceptance"} {
			step := PlanStep{Issue: key, Generation: 1, Task: task, Position: i + 1, Role: role, Type: roles[role].Type}
			if role == "acceptance" {
				step.AgentKey = "owner"
			}
			steps = append(steps, step)
		}
	}
	steps = append(steps, PlanStep{Issue: key, Generation: 1, Task: "k", Position: 1, Role: "implementer", AgentKey: "k", Type: roles["implementer"].Type})
	named := NameAgents(nil, steps, []KeyName{{Name: "k", AgentKey: "k", Generation: 1}})
	stepOf := func(task string, position int) PlanStep {
		t.Helper()
		for _, step := range named {
			if step.Task == task && step.Position == position {
				return step
			}
		}
		t.Fatalf("NameAgents gave no step %d of task %s", position, task)
		return PlanStep{}
	}
	if a, b := stepOf("a", 1).Agent, stepOf("b", 1).Agent; a != "implementer" || b != "" {
		t.Fatalf("NameAgents named a's implementer %q and b's %q, want the role's name and none", a, b)
	}

	for _, tc := range []struct {
		name    string
		step    PlanStep
		planned bool
		place   TaskPlace
		want    string
	}{
		{name: "a's implementer, named for the role", step: stepOf("a", 1), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 1}, want: "implementer"},
		{name: "b's implementer, with no name", step: stepOf("b", 1), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 1}, want: "implementer"},
		{name: "a's reviewer, named for the role", step: stepOf("a", 2), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 2}, want: "reviewer"},
		{name: "b's reviewer, with no name", step: stepOf("b", 2), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 2}, want: "reviewer"},
		{name: "a's retro, of its implementer named for the role", step: stepOf("a", 1), planned: true, place: TaskPlace{Kind: PlaceRetro}, want: "implementer"},
		{name: "b's retro, of its implementer with no name", step: stepOf("b", 1), planned: true, place: TaskPlace{Kind: PlaceRetro}, want: "implementer"},
		{name: "a merge", place: TaskPlace{Kind: PlaceMerge}, want: "merger"},
		{name: "the step of an agent of a key", step: stepOf("k", 1), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 1}, want: "k"},
		{name: "a's acceptance, the owner's", step: stepOf("a", 3), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 3}},
		{name: "b's acceptance, the owner's", step: stepOf("b", 3), planned: true, place: TaskPlace{Kind: PlaceStep, Position: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			waits, waitsOn := PlaceClaim(tc.step, tc.planned, tc.place)
			row := pods.RunningRow{Task: tc.step.Task, Kind: tc.place.Kind, Position: tc.place.Position}
			if tc.planned {
				row.Role, row.Key, row.Agent, row.At = tc.step.Role, tc.step.AgentKey, string(tc.step.Agent), tc.step.Position
			}
			runs, runsOn := stepOfRow(row).Claim()
			if waitsOn != (tc.want != "") || waits.String() != tc.want {
				t.Fatalf("the act waits on the claim %q (%t), want %q", waits, waitsOn, tc.want)
			}
			if runs != waits || runsOn != waitsOn {
				t.Fatalf("the act runs on the claim %q (%t), want %q (%t), the claim it waits on", runs, runsOn, waits, waitsOn)
			}
		})
	}
}

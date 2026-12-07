package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The owner's place of a part's acceptance (`acceptance:owner`, a step of the key owner, which
// names no agent) runs on the sub-owner of the task the part is a part of, and the owner's place
// of a task of the top level on the issue's own architect, by the one statement of the owner of a
// task (ownerOfTask): PlaceClaim over the task's PartOf, StepWorkerAt before the step's row
// stands, which reads PlaceClaim, and StepWorkerOfRunning over the running step read from its row,
// which carries the task's part_of (pods.RunningRow.PartOf, stepOfRow).
//
// The control is each of them answering the issue's own architect for every owner's place, as
// before parts (claim.NewToken of the architect): each part's row fails, and the row of a task of
// the top level still passes.
func TestTheOwnersPlaceOfAPartRunsOnItsTasksSubOwner(t *testing.T) {
	t.Parallel()
	const project, key = "legion", "LEGION-209"
	work := PlanStep{Task: "f1", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}
	owner := PlanStep{Task: "f1", Position: 2, Role: "acceptance", AgentKey: "owner"}
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	for _, tc := range []struct {
		name, partOf string
		want         claim.Token
	}{
		{name: "a part of task f", partOf: "f", want: "legion-legion-legion-209-sub-owner-f"},
		{name: "a part of the part f1", partOf: "f1", want: "legion-legion-legion-209-sub-owner-f1"},
		{name: "a task of the top level", want: "legion-legion-legion-209-architect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, byTask := range []bool{false, true} {
				if got, err := PlaceClaim(project, key, claim.RoleArchitect, owner, true, byTask, tc.partOf); err != nil || got != tc.want {
					t.Errorf("PlaceClaim of the owner's place (byTask %t) = %q, %v; want %s", byTask, got, err, tc.want)
				}
				row, found := StepRowOf(nil, claim.RoleArchitect, owner.Task, at.Position)
				if got, err := StepWorkerAt(project, key, claim.RoleArchitect, row, found, at, []PlanStep{work, owner}, byTask, tc.partOf); err != nil || got != tc.want {
					t.Errorf("StepWorkerAt of the owner's place (byTask %t) = %q, %v; want %s", byTask, got, err, tc.want)
				}
				running := stepOfRow(pods.RunningRow{Task: owner.Task, Kind: PlaceStep, Position: at.Position, Role: owner.Role, Key: owner.AgentKey,
					At: at.Position, ByTask: byTask, PartOf: tc.partOf})
				if running.PartOf != tc.partOf || running.RunsAsAgent != "" {
					t.Fatalf("the running step of the owner's place (byTask %t) = %+v, want PartOf %q and no agent", byTask, running, tc.partOf)
				}
				if got, err := StepWorkerOfRunning(project, key, running, nil); err != nil || got != tc.want {
					t.Errorf("StepWorkerOfRunning of the owner's place (byTask %t) = %q, %v; want %s", byTask, got, err, tc.want)
				}
			}
		})
	}
}

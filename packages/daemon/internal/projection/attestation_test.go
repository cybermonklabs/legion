package projection

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTaskViewsDistinguishOwnStepPassAndAttestationWait(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208"}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	passed := record.PlanTask{Task: "a", State: record.TaskPassed, Place: place, PassedHead: "implementation-a"}
	view := taskView(&issue, &passed, record.RunningStep{Phase: phase.Implementing, Role: claim.RoleImplementer, Agent: "implementer"}, nil, nil, nil, nil, "")
	if view.State != "passed" || view.Phase != string(phase.Done) || view.Role != "" || view.Agent != "" || view.Wait != "" {
		t.Fatalf("own-step-passed work was served as running, waiting or final done: %+v", view)
	}
	waiting := record.PlanTask{Task: "c", State: record.TaskRunning, Place: place, Needs: []string{"a"}, StepWait: record.StepWaitAttestation}
	view = taskView(&issue, &waiting, record.RunningStep{Phase: phase.Testing, Role: claim.RoleTester, Agent: "tester"}, nil, nil, nil, nil, "")
	if view.State != "running" || view.Phase != "testing" || view.Wait != "attestation" || view.WaitsFor != nil {
		t.Fatalf("the attester's input wait was confused with an agent wait or editable task: %+v", view)
	}
}

func TestTaskViewKeepsQualifiedNeedsSeparateFromLocalIDs(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208"}
	row := record.PlanTask{Task: "verify", Needs: []string{"build"}, Qualified: []record.TaskRef{
		{Issue: "LEGION-210", Task: "build", Block: "occurrence-1"},
		{Issue: "LEGION-209", Task: "build", Block: "occurrence-2"},
	}}
	check := func(task record.PlanTask, want string) {
		t.Helper()
		view := taskView(&issue, &task, record.RunningStep{}, nil, nil, nil, nil, "")
		wire, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(wire, &fields); err != nil {
			t.Fatal(err)
		}
		if got := string(fields["needs"]); got != `["build"]` {
			t.Errorf("needs = %s, want only the local ID", got)
		}
		if got := string(fields["qualifiedNeeds"]); got != want {
			t.Errorf("qualifiedNeeds = %s, want %s", got, want)
		}
	}
	check(row, `["dispatch://LEGION-210/artifact/plan-md#b-build","dispatch://LEGION-209/artifact/plan-md#b-build"]`)
	row.Qualified = nil
	check(row, `[]`)
}

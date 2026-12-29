package projection

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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

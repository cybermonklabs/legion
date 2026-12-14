package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A start that open children hold names what it was for (heldCause). The awaiting_children
// notice has no field for a deployment role's pass or fail, which its phase-finished notice names
// as step_verdict, so the cause names it: a held start of a step that failed reads as a fail, and
// one that passed as a pass, not as a bare completion.
func TestAHeldStepOfADeploymentRoleNamesItsPassOrFail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		trigger TriggerKind
		verdict string
	}{
		{TriggerStepPassed, "pass"},
		{TriggerStepFailed, "fail"},
	} {
		replaced := record.Notice{Kind: "phase-finished", Role: "checker", Phase: phase.Step, Summary: "Checked.", StepVerdict: tc.verdict}
		got := heldCause(tc.trigger, phase.Step, "checker", replaced, "")
		if want := "the checker reported " + tc.verdict + " for its step"; got != want {
			t.Errorf("heldCause(%s) = %q, want %q", tc.trigger, got, want)
		}
		if !strings.Contains(childrenWaitReason("LEGION-1", childrenHold{Cause: got, Open: []record.OpenChild{{Key: "LEGION-2", Status: "todo"}}}), tc.verdict) {
			t.Errorf("the wait reason of a held %s does not name %q", tc.trigger, tc.verdict)
		}
	}
}

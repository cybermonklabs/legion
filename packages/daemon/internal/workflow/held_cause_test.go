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
	causes := map[string]string{}
	for _, tc := range []struct {
		trigger TriggerKind
		verdict string
	}{
		{TriggerStepPassed, "pass"},
		{TriggerStepFailed, "fail"},
	} {
		replaced := record.Notice{Kind: "phase-finished", Role: "checker", Phase: phase.Step, Summary: "Checked.", StepVerdict: tc.verdict}
		got := heldCause(tc.trigger, phase.Step, "checker", replaced, "")
		if !strings.Contains(got, tc.verdict) || !strings.Contains(got, "checker") {
			t.Errorf("heldCause(%s) = %q, want it to name the checker and its %s", tc.trigger, got, tc.verdict)
		}
		causes[tc.verdict] = got
		if !strings.Contains(childrenWaitReason("LEGION-1", childrenHold{Cause: got, Open: []record.OpenChild{{Key: "LEGION-2", Status: "todo"}}}), tc.verdict) {
			t.Errorf("the wait reason of a held %s does not name %q", tc.trigger, tc.verdict)
		}
	}
	if causes["pass"] == causes["fail"] {
		t.Errorf("a held pass and a held fail both read %q, want causes that differ", causes["pass"])
	}
}

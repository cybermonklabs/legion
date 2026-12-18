package record

import (
	"maps"
	"testing"
)

// gatedPlan is a plan of planIssue whose task a says it merges and runs `implementer`, b runs
// `implementer` and passed at b1, and c, which needs both, runs `tester` alone, so it attests both.
// a stands as gate says: at its gate, its one step passed at a1 and waiting for attestation there;
// or still running that step.
func gatedPlan(gate bool) *StoredPlan {
	stored := basePlan(
		baseTask{"a", nil, "legion/LEGION-208.a", []string{"implementer"}},
		baseTask{"b", nil, "legion/LEGION-208.b", []string{"implementer"}},
		baseTask{"c", []string{"a", "b"}, "legion/LEGION-208.c", []string{"tester"}})
	stored.TaskAttestations = true
	for i := range stored.Tasks {
		task := &stored.Tasks[i]
		switch task.Task {
		case "a":
			task.Merges, task.Place, task.PassedHead = true, TaskPlace{Kind: PlaceStep, Position: 1}, "a1"
			if gate {
				task.StepWait = StepWaitAttestation
			}
		case "b":
			task.State, task.PassedHead = TaskPassed, "b1"
		}
	}
	return &stored
}

// An attester joins and reads the head of an input that waits at its merge's gate (CHECK's
// inputPassed, the record's copy of the core's joinInputs and completionInputs): with a at its
// gate, c's join takes a at a1 and b at b1, and so does the read c's completion must hold. With a
// still at its step, neither is ready, as for any input whose steps have not passed.
//
// The fault is the join of the release before, which takes only an input whose steps passed (passed,
// verifying or done): under it c waits for its join forever while a's gate waits for c's
// attestation, as a driven plan of a merging input and its tester stood.
func TestAnAttesterJoinsAnInputThatWaitsAtItsMergesGate(t *testing.T) {
	want := map[string]string{"a": "a1", "b": "b1"}
	for _, gate := range []bool{true, false} {
		stored := gatedPlan(gate)
		joined, ready := stored.JoinInputs("c")
		if ready != gate || gate && !maps.Equal(joined, want) {
			t.Errorf("with a at its gate %t, JoinInputs(c) = %v, %t, want %v, %t", gate, joined, ready, want, gate)
		}
		read, ready := stored.CompletionInputs("c", 1)
		if ready != gate || gate && !maps.Equal(read, want) {
			t.Errorf("with a at its gate %t, CompletionInputs(c, 1) = %v, %t, want %v, %t", gate, read, ready, want, gate)
		}
	}
}

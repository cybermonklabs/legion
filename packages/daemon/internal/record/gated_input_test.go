package record

import (
	"maps"
	"testing"
)

// A task that attests an input that merges by itself reads it at the head its last step passed,
// also while the input waits at its merge's gate, which waits for that attestation; a task that
// needs the input and does not attest it waits for the merge. A merges by itself (implementer,
// reviewer, acceptance); T, a tester alone, needs A and names it in attests; B, an implementer, only needs A.
// While A's last step is open neither joins it. With A's last step passed at its merge's gate, and
// with A passed and not merged, T's join and its tester's completion read A at a1, and B's join
// does not. Once A's merge was taken, which leaves A done, both read A at a1.
//
// The fault it catches is the attester held until a merge that waits for its attestation, or the
// dependent started before that merge (its control: JoinInputs reading every input by StepsPassed
// alone, under which T reads nothing at the gate and B joins A when it passed).
func TestAnAttesterJoinsAnInputThatWaitsAtItsMergesGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     TaskState
		wait      StepWait
		attester  bool
		dependent bool
	}{
		{name: "last step still open", state: TaskRunning},
		{name: "last step passed at the merge gate", state: TaskRunning, wait: StepWaitAttestation, attester: true},
		{name: "passed steps but not yet merged", state: TaskPassed, attester: true},
		{name: "merge is done", state: TaskDone, attester: true, dependent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := basePlan(
				baseTask{"a", nil, "legion/LEGION-208.a", []string{"implementer", "reviewer", "acceptance"}},
				baseTask{"b", []string{"a"}, "legion/LEGION-208.b", []string{"implementer"}},
				baseTask{"t", []string{"a"}, "legion/LEGION-208.t", []string{"tester"}})
			p.TaskAttestations = true
			p.Tasks[2].Attests = []string{"a"}
			a := &p.Tasks[0]
			a.Merges, a.State, a.StepWait, a.PassedHead = true, tc.state, tc.wait, "a1"
			a.Place = TaskPlace{Kind: PlaceStep, Position: 3}
			if tc.state == TaskDone {
				a.Place = TaskPlace{Kind: PlaceMerge}
			}
			want := map[string]string{"a": "a1"}
			for _, task := range []struct {
				id    string
				ready bool
			}{{"t", tc.attester}, {"b", tc.dependent}} {
				if got, ready := p.JoinInputs(task.id); ready != task.ready || ready && !maps.Equal(got, want) {
					t.Errorf("JoinInputs(%s) = %v, %t; want ready %t, with %v if ready", task.id, got, ready, task.ready, want)
				}
			}
			if got, ready := p.CompletionInputs("t", 1); ready != tc.attester || ready && !maps.Equal(got, want) {
				t.Errorf("CompletionInputs(t, 1) = %v, %t; want ready %t, with %v if ready", got, ready, tc.attester, want)
			}
		})
	}
}

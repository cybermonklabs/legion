package workflow

import (
	"slices"
	"testing"
)

// The passed case is ProgressStalls.sM, outside the PassedNoMerge invariant.
// The gate case has the same read at the merge's attestation wait. The read
// compared v's pass of w at r but did not find r in t's head.
func TestMergeMissingAttestationHeadRejoins(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	for _, tc := range []struct {
		name  string
		state TaskState
		wait  string
		at    int64
	}{
		{name: "passed", state: TaskPassed, at: 2},
		{name: "gate", state: TaskRunning, wait: WaitAttestation, at: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := Task{ID: "t", Line: []LineStep{test, merge}, At: tc.at, State: tc.state, Wait: tc.wait,
				Needs: []string{"w", "v"}, PassedHead: "h", JoinedHead: "h",
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true}
			s := State{Attests: true, RunningAgentsKnown: true, Tasks: []Task{
				{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}},
				{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv", JoinedHead: "hv", JoinedInputs: []Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}},
				m,
			}, Evidence: []Attestation{
				{Task: "w", Attester: "t", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "rt", Verdict: VerdictPass},
				{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass},
			}}
			if !readStands(s, m) || containsAttestationHeads(s, m) || !joinedCurrent(s.Tasks, m) {
				t.Fatalf("fixture does not have a standing current join that lacks the attestation head")
			}
			got, effects := Step(s, NewSettle(5))
			task := got.Tasks[2]
			if tc.state == TaskPassed {
				if task.State != TaskPassed || task.Wait != "" || task.At != 2 || task.Pass != 0 ||
					task.JoinAttempt != 0 || len(effects) != 0 {
					t.Fatalf("passed merge witness changed: task = %+v; effects = %+v", task, effects)
				}
				return
			}
			if task.State != TaskRunning || task.Wait != WaitJoin || task.At != 1 || task.Pass != 1 || task.JoinAttempt != 1 ||
				!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" && e.Join.Attempt == 1 }) {
				t.Fatalf("missing attestation head: task = %+v; effects = %+v; want t rejoined at its tester", task, effects)
			}
		})
	}
}

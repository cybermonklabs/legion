package workflow

import (
	"fmt"
	"slices"
	"testing"
)

// A need carried from an ended change whose work did not merge joins as nothing and is attested by
// no step (the copy's carriedUnmerged, joinIds and attestedInputs): x, which needs a, joins ready
// with no input of a, and t, a tester of a, attests nothing of a. The controls: a need of the running
// change at the same head joins at it and is attested; and a carried need the running change sent
// back to work, running again, holds the join until it passes.
//
// The fault it catches is a join that reads a carried need at its passed head (never ready at an
// empty head) and a tester that lists it (waiting for a pass on a head no evidence gives).
func TestACarriedUnmergedNeedJoinsAsNothing(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "it", Attests: true}
	x := Task{ID: "x", State: TaskRunning, Needs: []string{"a"}, Line: []LineStep{impl}}
	tester := Task{ID: "t", State: TaskRunning, At: 1, Needs: []string{"a"}, Line: []LineStep{test}}
	for _, tc := range []struct {
		name     string
		a        Task
		inputs   []Input
		ready    bool
		attested []string
	}{
		{name: "carried at an empty head", a: Task{ID: "a", State: TaskDone, Line: []LineStep{impl}, EndedUnmerged: true},
			ready: true},
		{name: "carried at a head that never merged", a: Task{ID: "a", State: TaskDone, PassedHead: "h1", Line: []LineStep{impl}, EndedUnmerged: true},
			ready: true},
		{name: "control: a need of the running change", a: Task{ID: "a", State: TaskDone, PassedHead: "h1", Line: []LineStep{impl}},
			inputs: []Input{{Key: "a", Head: "h1"}}, ready: true, attested: []string{"a"}},
		{name: "control: a carried need running again", a: Task{ID: "a", State: TaskRunning, At: 1, PassedHead: "h1", Line: []LineStep{impl}, EndedUnmerged: true},
			attested: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := []Task{tc.a, tester, x}
			inputs, ready := joinInputs(tasks, x, false)
			if ready != tc.ready || !slices.Equal(inputs, tc.inputs) {
				t.Errorf("x's join over a %+v = %v (ready %t), want %v (ready %t)", tc.a, inputs, ready, tc.inputs, tc.ready)
			}
			if got := attestedInputs(State{Attests: true, Tasks: tasks}, tester, 1); !slices.Equal(got, tc.attested) {
				t.Errorf("t's attested inputs over a %+v = %v, want %v", tc.a, got, tc.attested)
			}
		})
	}
}

// A carried task the running change sends back to its own work is that change's work again. The
// return of a (returnInput), done and marked carried unmerged, clears its mark, so once a passes at
// a new head h2, x, which needs a, joins it at h2 and t, a tester of a, attests it. The rejoin of a
// carried tester (rejoinAttester) clears its mark alike.
//
// The fault it catches is a mark that outlives the return or the rejoin, under which the new work
// at h2 is left out of the join and the attestation.
func TestAReturnedCarriedTaskIsItsChangesWork(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "it", Attests: true}
	t.Run("returnInput", func(t *testing.T) {
		t.Parallel()
		tester := Task{ID: "t", State: TaskRunning, At: 1, Needs: []string{"a"}, Line: []LineStep{test}}
		x := Task{ID: "x", State: TaskRunning, Needs: []string{"a"}, Line: []LineStep{impl}}
		s := msBase()
		s.Tasks = []Task{{ID: "a", State: TaskDone, At: 1, Line: []LineStep{impl}, EndedUnmerged: true}, tester, x}
		st := &stepping{s: s, at: 200}
		st.returnInput(0, 1, FailedInput{Task: "t", Input: "a"}, Handoff{})
		a := st.s.Tasks[0]
		if a.EndedUnmerged || a.State != TaskRunning {
			t.Fatalf("a after its return = %s, marked %t; want running with no mark", a.State, a.EndedUnmerged)
		}
		a.State, a.PassedHead = TaskPassed, "h2"
		tasks := []Task{a, tester, x}
		if inputs, ready := joinInputs(tasks, x, false); !ready || !slices.Equal(inputs, []Input{{Key: "a", Head: "h2"}}) {
			t.Errorf("x's join over the reworked a = %v (ready %t), want a at h2", inputs, ready)
		}
		if got := attestedInputs(State{Attests: true, Tasks: tasks}, tester, 1); !slices.Equal(got, []string{"a"}) {
			t.Errorf("t's attested inputs over the reworked a = %v, want [a]", got)
		}
	})
	for _, carried := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejoinAttester carried=%t", carried), func(t *testing.T) {
			t.Parallel()
			s := msBase()
			s.Tasks = []Task{{ID: "a", State: TaskPassed, At: 1, PassedHead: "h1", Line: []LineStep{impl}},
				{ID: "t", State: TaskPassed, At: 1, Needs: []string{"a"}, Line: []LineStep{test}, EndedUnmerged: true}}
			st := &stepping{s: s, at: 200}
			st.rejoinAttester(1, carried)
			if tester := st.s.Tasks[1]; tester.EndedUnmerged || tester.State != TaskRunning {
				t.Errorf("t after its rejoin = %s, marked %t; want running with no mark", tester.State, tester.EndedUnmerged)
			}
		})
	}
}

func TestACarriedUnmergedInputNeedsNoAttestationHead(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "it", Attests: true}
	pass := Attestation{Task: "a", Attester: "t", Position: 1, SourceHead: "h1", ReadHead: "r1", Verdict: "pass"}
	for _, carried := range []bool{true, false} {
		t.Run(fmt.Sprintf("carried=%t", carried), func(t *testing.T) {
			t.Parallel()
			a := Task{ID: "a", State: TaskDone, PassedHead: "h1", Line: []LineStep{impl}, EndedUnmerged: carried}
			tester := Task{ID: "t", State: TaskPassed, At: 1, Needs: []string{"a"}, Line: []LineStep{test}}
			x := Task{ID: "x", State: TaskRunning, Needs: []string{"a"}, JoinedHead: "j1", Line: []LineStep{impl}}
			s := State{Attests: true, Tasks: []Task{a, tester, x}, Evidence: []Attestation{pass}}
			heads, held := neededAttestationHeads(s, x), heldAttestationHeads(s, x)
			if carried && (len(heads) != 0 || !held) {
				t.Errorf("x over a carried a needs the heads %v and holds them %t; want none needed and held", heads, held)
			}
			if !carried && (!slices.Equal(heads, []Input{{Key: "attestation:a:t:1", Head: "r1"}}) || held) {
				t.Errorf("control: x over a needs the heads %v and holds them %t; want t's read head r1, not held by j1", heads, held)
			}
		})
	}
}

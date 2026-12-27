package workflow

import "testing"

// readinessState is a merge whose input a is implemented by one agent and checked by a task c that
// has not run yet: no evidence stands. The merge must hold, a must not complete, and c must still
// be able to start and to be joined — a gate that refuses and strands the checker that would clear
// it has traded one fault for a worse one.
func readinessState() (State, Task, Task) {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "impl-a"}
	check := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true, Agent: "test-c"}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	a := Task{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, PassedHead: "ha", JoinedHead: "ha",
		JoinedInputs: []Input{{Key: "head:a", Head: "ha"}}, ReadCompared: []Input{}, ReadComparedKnown: true}
	c := Task{ID: "c", Needs: []string{"a"}, Line: []LineStep{check, merge}, At: 1, State: TaskRunning,
		JoinedHead: "ha", JoinedInputs: []Input{{Key: "head:c", Head: "ha"}, {Key: "a", Head: "ha"}},
		ReadCompared: []Input{{Key: "a", Head: "ha"}}, ReadComparedKnown: true}
	return State{Attests: true, Generation: 3, Tasks: []Task{a, c}}, a, c
}

// TestAHeldMergeStrandsNoChecker reads the readiness the hold must preserve while no pass stands:
// the merge is refused and a is not completed, and the checker is neither taken off its step nor
// cut off from its join. The planted fault beside it is the point of the case: with the checker's
// step taken away, the same reading must go red, or it is not testing readiness at all.
func TestAHeldMergeStrandsNoChecker(t *testing.T) {
	t.Parallel()
	s, a, c := readinessState()
	if independentlyAttested(s, c) {
		t.Fatalf("with no pass of a at all the merge of c reads independently attested: this case proves nothing")
	}
	if _, ready := joinInputs(s.Tasks, c); !ready {
		t.Errorf("c's join is not ready while the merge is held: a held merge must not stop a join becoming ready")
	}
	if step, ok := stepAt(c, c.At); !ok || !step.Attests || step.Agent != "test-c" {
		t.Errorf("c no longer stands at its checking step (%+v, found %t): a held merge must not take the checker off its step", step, ok)
	}
	if c.State != TaskRunning || c.Wait == WaitAttestation && c.At != 1 {
		t.Errorf("c stands %s waiting %q: the checker that would clear the hold must still be able to run", c.State, c.Wait)
	}
	if a.State == TaskDone {
		t.Errorf("a reads done with no pass of it standing: the completion decision must hold it too")
	}

	// The planted fault: take the checker's step away. The readings above must not all survive it.
	stranded, _, held := readinessState()
	held.Line = held.Line[1:]
	stranded.Tasks = putTask(stranded.Tasks, 1, held)
	step, ok := stepAt(held, held.At)
	if ok && step.Attests {
		t.Errorf("control: the stranded plan still stands at a checking step (%+v), so this case cannot see a checker stranded", step)
	}
	if independentlyAttested(stranded, held) {
		t.Errorf("control: the stranded plan reads independently attested, so the hold is not what keeps it waiting")
	}
}

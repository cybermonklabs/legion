package workflow

import (
	"slices"
	"strings"
	"testing"
)

// readinessState is a merge whose input a is implemented by one agent and checked by a task c that
// has not run yet: no pass of a stands. With passed false a's own implementation has not passed,
// which is the state a stranded checker would be left in — its join cannot become ready.
func readinessState(passed bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "impl-a"}
	check := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true, Agent: "test-c"}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	a := Task{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskRunning}
	if passed {
		a.State, a.PassedHead, a.JoinedHead = TaskPassed, "ha", "ha"
		a.JoinedInputs = []Input{{Key: "head:a", Head: "ha"}}
		a.ReadComparedKnown = true
	}
	c := Task{ID: "c", Needs: []string{"a"}, Line: []LineStep{check, merge}, At: 1, State: TaskRunning,
		JoinedHead: "ha", JoinedInputs: []Input{{Key: "head:c", Head: "ha"}, {Key: "a", Head: "ha"}},
		ReadCompared: []Input{{Key: "a", Head: "ha"}}, ReadComparedKnown: true}
	return State{Attests: true, Generation: 3, Tasks: []Task{a, c}}
}

// readinessFaults reads, out of a state the product produced, everything a held merge must not
// have done to the checker that would clear it: taken it off its attesting step, stopped it
// running, or left its join unable to become ready.
func readinessFaults(s State) []string {
	var wrong []string
	c, ok := taskOf(s.Tasks, "c")
	if !ok {
		return []string{"the settled state holds no c at all"}
	}
	if c.State != TaskRunning {
		wrong = append(wrong, "c reads "+string(c.State)+", so the checker that would clear the hold cannot run")
	}
	step, at := stepAt(c, c.At)
	if !at || !step.Attests || step.Agent != "test-c" {
		wrong = append(wrong, "c no longer stands at its checking step")
	}
	if _, ready := joinInputs(s.Tasks, c); !ready {
		wrong = append(wrong, "c's join cannot become ready")
	}
	return wrong
}

// TestAHeldMergeStrandsNoChecker runs the hold through Step and reads the state Step produced: the
// merge is not released and its input is not completed, and the checker is still running at its
// attesting step with its join ready. The control runs the same readings over a state whose input
// has not passed, where the join cannot be ready, so the readings are shown able to report a
// stranded checker rather than only able to agree with a fixture.
func TestAHeldMergeStrandsNoChecker(t *testing.T) {
	t.Parallel()
	held, _ := Step(readinessState(true), NewSettle(100))
	a, _ := taskOf(held.Tasks, "a")
	c, _ := taskOf(held.Tasks, "c")
	t.Logf("after the settle: a is %s at %d, c is %s at %d waiting %q", a.State, a.At, c.State, c.At, c.Wait)
	if independentlyAttested(held, c) {
		t.Fatalf("with no pass of a standing the merge of c reads independently attested: this case proves nothing")
	}
	if a.State == TaskDone {
		t.Errorf("the settle completed a with no pass of it standing: the completion decision must hold it")
	}
	if c.At >= 1 && c.At <= int64(len(c.Line)) && c.Line[c.At-1].Phase == Merging {
		t.Errorf("the settle released c's merge with no pass of a standing")
	}
	if wrong := readinessFaults(held); len(wrong) > 0 {
		t.Errorf("the held merge stranded its checker: %s", strings.Join(wrong, "; "))
	}

	// One product-produced state per reading, each tripping its own and named by what it reports.
	for _, tc := range []struct {
		name  string
		state State
		want  string
	}{
		{name: "the input has not passed", state: readinessState(false), want: "join cannot become ready"},
		{name: "the checker stands past its checking step", state: readinessAt(2), want: "no longer stands at its checking step"},
		{name: "the checker is stopped", state: readinessStopped(), want: "cannot run"},
	} {
		settled, _ := Step(tc.state, NewSettle(100))
		wrong := readinessFaults(settled)
		if !slices.ContainsFunc(wrong, func(said string) bool { return strings.Contains(said, tc.want) }) {
			t.Errorf("control %q: the readings report %v, want one of them to say %q: a reading that cannot fire is not coverage",
				tc.name, wrong, tc.want)
		}
	}
}

// readinessAt stands the checker at another place of its line, which is what a checker taken off
// its checking step reads as.
func readinessAt(place int64) State {
	s := readinessState(true)
	c, _ := taskOf(s.Tasks, "c")
	c.At = place
	s.Tasks = putTask(s.Tasks, 1, c)
	return s
}

// readinessStopped stops the checker, which is what a checker whose work was taken away reads as.
func readinessStopped() State {
	s := readinessState(true)
	c, _ := taskOf(s.Tasks, "c")
	c.State = TaskStopped
	s.Tasks = putTask(s.Tasks, 1, c)
	return s
}

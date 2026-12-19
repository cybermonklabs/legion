package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestStepReadmitted(t *testing.T) {
	t.Parallel()
	for _, c := range readmittedSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

// carriedOwe is the carry of o, an owe the re-admission left, to the issue's generation.
func carriedOwe(id core.EffectID, o Owed) Effect {
	return Effect{ID: id, Kind: EffectCarryOwe, Owe: Owe{Claim: o.Claim, Role: o.Role, Task: o.Task, Place: o.Place, Entry: o.Entry}}
}

// readmittedSequences are the opening of a generation: the state is the one the loader reads for
// readmitted once a re-admission wrote generation 4 (its plan carried, the open runs it carries moved
// to 4), with the owes and the other open runs of generation 3 it left. Where the opening withdraws
// an owe, the fact's settle that follows it ends the run it left open.
func readmittedSequences() []sequence {
	line := []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester},
	}
	testerOwed := Owed{Effect: 5, Claim: cTester, Task: "a", Place: 2, Role: Tester, Entry: 1}
	carriedRun := OpenRun{Generation: 4, Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1}
	stands := State{Issue: issueKey, Tree: issueKey, Generation: 4, Owner: owner, MovedAt: 100,
		Tasks:      []Task{{ID: "a", Line: line, At: 2, State: TaskRunning}},
		Runs:       []Run{{Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true}},
		Owed:       []Owed{testerOwed},
		OpenRuns:   []OpenRun{carriedRun},
		Entries:    []RoleEntry{{Role: Tester, Entry: 1}},
		LastEffect: 5,
	}
	carried := with(stands, func(s *State) { s.LastEffect = 6 })

	// movedBack: the carried plan stands task a back at its implementation step, so the owe of its
	// test step and that step's run, left at generation 3, are no longer the new generation's.
	leftRun := OpenRun{Generation: 3, Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1}
	movedBack := with(stands, func(s *State) {
		s.Tasks[0].At = 1
		s.Runs = nil
		s.OpenRuns = []OpenRun{leftRun}
	})
	movedBackOpened := with(movedBack, func(s *State) {
		s.Owed = nil
		s.LastEffect = 6
	})
	movedBackSettled := with(movedBackOpened, func(s *State) {
		s.OpenRuns = nil
		s.LastEffect = 7
	})

	// passed: task a passed its line at generation 3, so its owe is no start of the new generation.
	passed := with(stands, func(s *State) {
		s.Tasks[0].State = TaskPassed
		s.OpenRuns = []OpenRun{leftRun}
	})
	passedOpened := with(passed, func(s *State) {
		s.Owed = nil
		s.LastEffect = 6
	})

	// fresh: a re-admission that carries no plan reads today's line with no task of a plan, at no
	// place, so it carries no owe the generation left.
	fresh := State{Issue: issueKey, Tree: issueKey, Generation: 4, Owner: owner, MovedAt: 100,
		Tasks:      []Task{{Line: line, State: TaskRunning}},
		Owed:       []Owed{{Effect: 5, Claim: cTester, Task: "a", Place: 2, Role: Tester, Entry: 1}},
		OpenRuns:   []OpenRun{leftRun},
		LastEffect: 5,
	}
	freshOpened := with(fresh, func(s *State) {
		s.Owed = nil
		s.LastEffect = 6
	})

	// heldStart: the start of task b, which waited for its agent at generation 3, is still held on
	// that generation's wait; the re-admission leaves it, and the next agent_available withdraws it.
	heldStart := with(stands, func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "b", Line: line, At: 1, State: TaskRunning})
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: cImplementer, Since: 50, Episode: 4,
			Start: Owe{Claim: cImplementer, Role: Implementer, Task: "b", Place: 1, Phase: Implementing}}}
	})

	return []sequence{
		{
			name:    "a carried owe stays owed, carried to the new generation, beside its carried run",
			control: "readmitted withdraws or leaves uncarried an owe whose task the new generation carries at its place",
			start:   stands,
			steps:   []step{{NewReadmitted(150), carried, []Effect{carriedOwe(6, testerOwed)}}},
		},
		{
			name:    "an owe at a place the new generation does not carry is withdrawn, and the settle ends its run",
			control: "readmitted carries an owe whose task stands at another place",
			start:   movedBack,
			steps: []step{
				{NewReadmitted(150), movedBackOpened, []Effect{mootStep(6, "LEG-7/a/2/tester/1", 5, core.RunEnd)}},
				{NewSettle(160), movedBackSettled, []Effect{stoppedEnd(7, leftRun)}},
			},
		},
		{
			name:    "an owe of a task the new generation does not run is withdrawn",
			control: "readmitted carries an owe whose task passed",
			start:   passed,
			steps:   []step{{NewReadmitted(150), passedOpened, []Effect{mootStep(6, "LEG-7/a/2/tester/1", 5, core.RunEnd)}}},
		},
		{
			name:    "a fresh generation carries nothing: every owe it left is withdrawn",
			control: "readmitted carries an owe into a generation that holds no plan",
			start:   fresh,
			steps:   []step{{NewReadmitted(150), freshOpened, []Effect{mootStep(6, "LEG-7/a/2/tester/1", 5, core.RunEnd)}}},
		},
		{
			name:    "a start held on the old generation's wait is left to the next agent_available",
			control: "readmitted withdraws the old generation's held starts",
			start:   heldStart,
			steps:   []step{{NewReadmitted(150), with(heldStart, func(s *State) { s.LastEffect = 6 }), []Effect{carriedOwe(6, testerOwed)}}},
		},
	}
}

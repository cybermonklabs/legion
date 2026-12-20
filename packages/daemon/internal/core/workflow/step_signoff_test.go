package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestStepSignOff(t *testing.T) {
	t.Parallel()
	for _, c := range signOffSequences() {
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

// signOffLine is the default steps' line: the implementer, the reviewer, the owner's acceptance,
// the retro and the merge.
func signOffLine() []LineStep {
	return []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Reviewing, Role: Reviewer, Claim: cReviewer},
		{Phase: Accepting, Role: Architect, Claim: owner, Owner: true},
		{Phase: Retro, Role: Implementer, Claim: cImplementer},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}
}

// signOffRow is the owner's sign-off of task a's acceptance at place, as the loader presents it:
// the acceptance's row completed at the moment of the sign-off, holding nothing else.
func signOffRow(place int64) Row {
	return Row{Task: "a", Place: place, Role: Architect, Completed: 200}
}

// atSignOff is task a of LEG-7, a plan that does not attest, standing at its owner's acceptance
// (place 3) of the default steps' line, signed off: the reviewer's completed row at place 2 is the
// report the acceptance accepts, and the acceptance's run, of no entry, is kept.
func atSignOff() State {
	reviewed := reviewedRow(DecisionApproved, "h2")
	reviewed.Place = 2
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 200, LastEffect: 4,
		Tasks: []Task{{ID: "a", Line: signOffLine(), At: 3, State: TaskRunning}},
		Runs:  []Run{run(2, Reviewer, cReviewer, 1), {Task: "a", Place: 3, Role: Architect, Claim: owner}},
		Rows:  []Row{reviewed, signOffRow(3)},
	}
}

func signOffSequences() []sequence {
	signed := atSignOff()
	movedOn := with(signed, func(s *State) {
		s.Tasks[0].At = 4
		s.Runs = append(s.Runs, run(4, Implementer, cImplementer, 1))
		s.Owed = []Owed{{Effect: 5, Claim: cImplementer, Task: "a", Place: 4, Role: Implementer, Entry: 1}}
		s.LastEffect = 7
	})
	acceptanceEnd := func(id core.EffectID) Effect {
		return stepEnd(id, StepRecord{Task: "a", Place: 3, Role: Architect, Result: ResultPassed})
	}

	// last is task a of a line whose last place is the owner's acceptance, with no retro and no merge.
	last := with(signed, func(s *State) { s.Tasks[0].Line = signOffLine()[:3] })
	lastDone := with(last, func(s *State) {
		s.Tasks[0].State = TaskDone
		s.LastEffect = 5
	})

	// first is task a of a line that starts at the owner's acceptance: no step stands before it.
	first := with(signed, func(s *State) {
		s.Tasks[0].Line, s.Tasks[0].At = signOffLine()[2:], 1
		s.Runs = []Run{{Task: "a", Place: 1, Role: Architect, Claim: owner}}
		s.Rows = []Row{signOffRow(1)}
	})

	// attestingSigned is an attesting plan whose task a waits for attestation at its acceptance,
	// signed off, on a line with no merge (implementer, reviewer, acceptance, retro), so no merge gate
	// holds its move.
	attestingSigned := with(signed, func(s *State) {
		s.Attests = true
		s.Tasks[0].Line, s.Tasks[0].Wait = signOffLine()[:4], WaitAttestation
	})
	attestingMoved := with(attestingSigned, func(s *State) {
		s.Tasks[0].At, s.Tasks[0].Wait = 4, ""
		s.Runs = append(s.Runs, run(4, Implementer, cImplementer, 1))
		s.Owed = []Owed{{Effect: 5, Claim: cImplementer, Task: "a", Place: 4, Role: Implementer, Entry: 1}}
		s.LastEffect = 7
	})

	unchangedCase := func(name, control string, s State) sequence {
		return sequence{name: name, control: control, start: s, steps: []step{unchanged(300, s)}}
	}

	return []sequence{
		{
			name: "a settle moves a task signed off at its owner's acceptance on a plan that does not attest to its next place, " +
				"carrying the accepted step's report, telling nothing, and a second settle moves nothing",
			control: "the settle never reads the sign-off of a plan that does not attest; or the move carries the acceptance's empty " +
				"row instead of the report of the step before it; or it tells the owner phase-finished; or the acceptance's run " +
				"does not end passed; or a second settle moves the task again",
			start: signed,
			steps: []step{
				{NewSettle(300), movedOn, []Effect{
					{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Entry: 1,
						Report: reviewHandoff(), Accepted: 2}},
					openStep(6, "LEG-7/a/4/implementer/1", 5),
					acceptanceEnd(7),
				}},
				unchanged(400, movedOn),
			},
		},
		{
			name:    "a settle makes done a task signed off at an acceptance that is the last place of its line, ending only the acceptance's run",
			control: "a sign-off at the last place of a line leaves the task at its acceptance; or it tells the owner phase-finished",
			start:   last,
			steps:   []step{{NewSettle(300), lastDone, []Effect{acceptanceEnd(5)}}},
		},
		unchangedCase("an issue beneath the signed-off issue still in the workflow refuses the sign-off: the settle changes nothing",
			"the sign-off pass reads no hold, or not Beneath", with(signed, func(s *State) { s.Beneath = []string{"LEG-9"} })),
		unchangedCase("a root resting on the signed-off issue's approval refuses the sign-off: the settle changes nothing",
			"the sign-off pass reads no hold, or not Resting", with(signed, func(s *State) {
				s.Resting = []RestingRoot{{Key: "LEG-20", Steps: []string{"spec"}, Phase: Implementing}}
			})),
		unchangedCase("an open Dispatch child refuses the sign-off: the settle changes nothing",
			"the sign-off pass reads no hold, or not OpenChildren", with(signed, openChildren(OpenChild{Key: "LEG-8", Status: "todo"}))),
		unchangedCase("with no sign-off, the acceptance's row holds no completion and nothing moves",
			"the sign-off pass reads no completion of the acceptance's row", with(signed, func(s *State) { s.Rows = s.Rows[:1] })),
		unchangedCase("in a tree that lingers, a signed-off task does not move",
			"the sign-off pass reads no linger", with(signed, func(s *State) { s.Lingers = true })),
		unchangedCase("a task held at its acceptance does not move on its sign-off",
			"the sign-off pass reads no task state", with(signed, func(s *State) { s.Tasks[0].State = TaskHeld })),
		unchangedCase("a task whose step at its acceptance waits does not move on its sign-off",
			"the sign-off pass reads no wait", with(signed, func(s *State) { s.Tasks[0].Wait = WaitJoin })),
		unchangedCase("an acceptance with no step before it is left: there is no step the sign-off accepts",
			"the sign-off pass reads no step before the acceptance", first),
		{
			name: "on an attesting plan the attestation settle moves a task signed off at its acceptance on, ending the acceptance's " +
				"run passed, and tells no phase-finished notice of the sign-off",
			control: "the attestation settle tells the owner phase-finished on the move out of the acceptance",
			start:   attestingSigned,
			steps: []step{{NewSettle(300), attestingMoved, []Effect{
				{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Entry: 1,
					Report: Handoff{Role: Architect}, Accepted: 2}},
				openStep(6, "LEG-7/a/4/implementer/1", 5),
				acceptanceEnd(7),
			}}},
		},
	}
}

// On a plan that attests the owner's sign-off moves the task as every move on moves it (the review
// of cybermonklabs/legion#11047, M1; the copy's SignOffCases.attesting_held and attesting_moves): on
// the default steps' line the acceptance is the task's last step and the line merges, so the move
// reads the merge's gate, which nothing opens, and the task waits for its attestation at its
// acceptance, its acceptance's run ended passed; on a line with no merge the task moves on to its
// retro. Neither tells a notice. Its fault: the pass leaves an attesting plan's sign-off alone (the
// engine's own move, which S4 deletes), so the task stays at its acceptance with no wait and its run
// open.
func TestStepSignOffOnAnAttestingPlan(t *testing.T) {
	t.Parallel()
	signed := with(atSignOff(), func(s *State) { s.Attests = true })
	noMerge := with(signed, func(s *State) { s.Tasks[0].Line = signOffLine()[:4] })
	for _, c := range []struct {
		name  string
		start State
		at    int64
		wait  string
		ended bool
	}{
		{"the default steps' line: the merge's gate holds the task at its acceptance", signed, 3, WaitAttestation, true},
		{"a line with no merge: the task moves on to its retro", noMerge, 4, "", true},
	} {
		got, effects := Step(c.start, NewSettle(300))
		a := got.Tasks[0]
		ended := false
		for _, f := range effects {
			if f.Kind == EffectNotice {
				t.Errorf("%s: the sign-off told a notice %+v; want none", c.name, f.Notice)
			}
			if f.Kind == EffectEndStep && f.Step.Place == 3 && f.Step.Result == ResultPassed {
				ended = true
			}
		}
		if a.At != c.at || a.Wait != c.wait || ended != c.ended {
			t.Errorf("%s: task a is at %d waiting %q, its acceptance's run ended passed %v; want at %d waiting %q, ended %v\n%s",
				c.name, a.At, a.Wait, ended, c.at, c.wait, c.ended, encoded(effects))
		}
	}
}

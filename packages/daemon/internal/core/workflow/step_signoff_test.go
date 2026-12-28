package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func signOffRefusal(effects []Effect) string {
	for _, e := range effects {
		if e.Kind == EffectRefuse {
			return e.Refuse.Code + ": " + e.Refuse.Words
		}
	}
	return ""
}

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

func signOffLine() []LineStep {
	return []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Reviewing, Role: Reviewer, Claim: cReviewer},
		{Phase: Accepting, Role: Architect, Claim: owner, Owner: true},
		{Phase: Retro, Role: Implementer, Claim: cImplementer},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}
}

func signOffRow(place int64) Row {
	return Row{Task: "a", Place: place, Role: Architect, Completed: 200}
}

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

	last := with(signed, func(s *State) { s.Tasks[0].Line = signOffLine()[:3] })
	lastDone := with(last, func(s *State) {
		s.Tasks[0].State = TaskDone
		s.LastEffect = 5
	})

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

	waitingOnInput := with(signed, func(s *State) {
		s.Tasks = []Task{
			{ID: "a", At: 1, State: TaskRunning, Wait: WaitJoin, Needs: []string{"b"},
				Line: signOffLine()[2:3]},
			{ID: "b", At: 1, State: TaskRunning, Line: signOffLine()[:1]},
		}
		s.Runs = []Run{{Task: "a", Place: 1, Role: Architect, Claim: owner}}
		s.Rows = []Row{{Task: "a", Place: 1, Role: Architect, Completed: 200}}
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
		unchangedCase("an open Dispatch child refuses the sign-off: the settle changes nothing",
			"the sign-off pass reads no hold, or not OpenChildren", with(signed, openChildren(OpenChild{Key: "LEG-8", Status: "todo"}))),
		{
			name: "an open Dispatch child that stands on the next change of its delivered work refuses no sign-off: the settle moves " +
				"the task as with no child open",
			control: "the sign-off pass holds on every open child, a delivered child's next change too",
			start:   with(signed, openChildren(OpenChild{Key: "LEG-8", Status: "todo", NextChange: true})),
			steps: []step{{NewSettle(300), with(movedOn, openChildren(OpenChild{Key: "LEG-8", Status: "todo", NextChange: true})), []Effect{
				{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Entry: 1,
					Report: reviewHandoff(), Accepted: 2}},
				openStep(6, "LEG-7/a/4/implementer/1", 5),
				acceptanceEnd(7),
			}}},
		},
		unchangedCase("with no sign-off, the acceptance's row holds no completion and nothing moves",
			"the sign-off pass reads no completion of the acceptance's row", with(signed, func(s *State) { s.Rows = s.Rows[:1] })),
		unchangedCase("in a tree that lingers, a signed-off task does not move",
			"the sign-off pass reads no linger", with(signed, func(s *State) { s.Lingers = true })),
		unchangedCase("a task stopped at its acceptance does not move on its sign-off",
			"the sign-off pass reads no task state", with(signed, func(s *State) { s.Tasks[0].State = TaskStopped })),
		unchangedCase("a saved acceptance with an unfinished input does not move on an earlier sign-off",
			"the sign-off pass reads no wait", waitingOnInput),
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

func TestASignOffOfAnAcceptanceFirstTaskMovesItOnWithNoReport(t *testing.T) {
	t.Parallel()
	first := with(atSignOff(), func(s *State) {
		s.Tasks[0].Line, s.Tasks[0].At = signOffLine()[2:], 1
		s.Runs = []Run{{Task: "a", Place: 1, Role: Architect, Claim: owner}}
		s.Rows = []Row{signOffRow(1)}
	})
	got, effects := Step(first, NewSettle(300))
	owed := false
	for _, f := range effects {
		if f.Kind == EffectNotice {
			t.Errorf("the sign-off told a notice %+v; want none", f.Notice)
		}
		if f.Kind == EffectOweTask && f.Owe.Task == "a" {
			owed = true
			if f.Owe.Report != (Handoff{}) || f.Owe.Accepted != 0 {
				t.Errorf("the start after the sign-off carries report %+v and accepted place %d; want no report and no accepted place", f.Owe.Report, f.Owe.Accepted)
			}
		}
	}
	if got.Tasks[0].At != 2 || !owed {
		t.Fatalf("after the sign-off task a is at %d, its next start owed %v; want it at its retro (2), owed\n%s", got.Tasks[0].At, owed, encoded(effects))
	}
}

func TestASignOffWhileTheJoinWaitsIsRefused(t *testing.T) {
	t.Parallel()
	waiting := with(atSignOff(), func(s *State) {
		s.Tasks[0].Wait = WaitJoin
		s.Rows = s.Rows[:1]
		s.Beneath = []string{"LEG-9"}
	})
	got, effects := Step(waiting, NewSignOff(300, "a"))
	if refused := signOffRefusal(effects); !strings.HasPrefix(refused, "SIGNOFF_JOIN_WAITING: ") || !reflect.DeepEqual(got.Tasks, waiting.Tasks) ||
		!reflect.DeepEqual(got.Rows, waiting.Rows) {
		t.Fatalf("the sign-off while the join waits was refused %q and left tasks %+v; want SIGNOFF_JOIN_WAITING, before the hold of the issue beneath, and nothing changed",
			refused, got.Tasks)
	}
	free := with(waiting, func(s *State) { s.Tasks[0].Wait, s.Beneath = "", nil })
	if _, effects := Step(free, NewSignOff(300, "a")); signOffRefusal(effects) != "" {
		t.Fatalf("the sign-off with no wait was refused %q; want it taken", signOffRefusal(effects))
	}
}

func TestASignOffThatLeavesAStaleJoinRejoinsTheTaskInTheSameStep(t *testing.T) {
	t.Parallel()
	start := func(uInput string) State {
		return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
			PullRequest: PullRequest{State: PullRequestOpen, Head: "j0", Number: 12, Task: "u"},
			Tasks: []Task{
				{ID: "u", Line: implementing(cImplA), At: 1, State: TaskRunning, PassedHead: "h0", JoinedHead: "h0",
					JoinedInputs: []Input{{Key: "head:u", Head: "h0"}}, ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "j0"},
				{ID: "t", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}, {Phase: Accepting, Role: Architect, Claim: owner, Owner: true}},
					At: 2, State: TaskRunning, Needs: []string{"u"}, JoinedHead: "j0", JoinedInputs: []Input{{Key: "u", Head: uInput}}, JoinAttempt: 1},
			},
			Runs: []Run{
				{Task: "u", Place: 1, Role: Implementer, Claim: cImplA, Entry: 2, Given: true},
				{Task: "t", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true},
				{Task: "t", Place: 2, Role: Architect, Claim: owner},
			},
			Rows: []Row{{Task: "t", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "h2", Completed: 150,
				Decision: ReviewDecision{State: DecisionApproved, Head: "h2"}}},
		}
	}
	for _, c := range []struct {
		name    string
		uInput  string
		rejoins bool
	}{
		{"t's joined inputs hold u at h0: the sign-off leaves its join stale, and t is joined again", "h0", true},
		{"control: t's joined inputs hold u at j0: its join stays current, and t stays passed", "j0", false},
	} {
		s := start(c.uInput)
		u := Report{Key: "u-impl", Claim: cImplA, Role: Implementer, Task: "u", Generation: 3, Serving: 3, Entry: 2, Commit: "j0",
			Summary: "implemented", Body: implBody, Record: "rec-u", Version: 1, Session: "s-u"}
		s, effects := Step(s, NewReport(200, u))
		if signOffRefusal(effects) != "" || s.Tasks[0].PassedHead != "j0" || !stepsPassed(s.Tasks[0]) {
			t.Fatalf("%s: u's report: refused %q, u passed %v at %q; want u passed at j0\n%s", c.name, signOffRefusal(effects),
				stepsPassed(s.Tasks[0]), s.Tasks[0].PassedHead, encoded(effects))
		}
		if !joinedCurrent(s.Tasks, s.Tasks[1], s.Attests) {
			t.Fatalf("%s: after u passed at j0, t's join is not current; the route needs it current through its joined head", c.name)
		}
		s, effects = Step(s, NewSignOff(300, "t"))
		if signOffRefusal(effects) != "" {
			t.Fatalf("%s: the sign-off was refused %q", c.name, signOffRefusal(effects))
		}
		after := s.Tasks[1]
		current := joinedCurrent(s.Tasks, after, s.Attests)
		started := slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectStartCarriedTask && e.CarriedTask == "t"
		})
		wantState, wantAttempt := TaskPassed, int64(1)
		if c.rejoins {
			wantState, wantAttempt = TaskRunning, 2
		}
		if after.State != wantState || after.Wait != "" || after.JoinAttempt != wantAttempt || !current || started != c.rejoins ||
			headOf(after.JoinedInputs, "u") != "j0" {
			t.Fatalf("%s: after sign-off got %+v, join current %v; want %s at attempt %d, u pinned at j0 and recheck start %v\n%s",
				c.name, after, current, wantState, wantAttempt, c.rejoins, encoded(effects))
		}
	}
}

func TestASettleRejoinsATaskThatNeedsTheTaskTheSignOffPassMoved(t *testing.T) {
	t.Parallel()
	start := func(aHead string) State {
		return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
			Tasks: []Task{
				{ID: "a", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}, {Phase: Accepting, Role: Architect, Claim: owner, Owner: true}},
					At: 2, State: TaskRunning},
				{ID: "b", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}, At: 1, State: TaskPassed, Needs: []string{"a"},
					PassedHead: aHead, JoinedHead: aHead, JoinedInputs: []Input{{Key: "a", Head: aHead}}, JoinAttempt: 1},
			},
			Runs: []Run{
				{Task: "a", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true},
				{Task: "a", Place: 2, Role: Architect, Claim: owner},
			},
			Rows: []Row{
				{Task: "a", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "h2", Completed: 150, Decision: ReviewDecision{State: DecisionApproved, Head: "h2"}},
				{Task: "a", Place: 2, Role: Architect, Completed: 200},
			}}
	}
	for _, c := range []struct {
		name    string
		aHead   string
		rejoins bool
	}{
		{"b's join holds a at h1: the sign-off of a leaves it stale, and b is joined again", "h1", true},
		{"control: b's join holds a at h2: it stays current, and b stays passed", "h2", false},
	} {
		s, effects := Step(start(c.aHead), NewSettle(300))
		a, b := s.Tasks[0], s.Tasks[1]
		if !stepsPassed(a) || a.PassedHead != "h2" {
			t.Fatalf("%s: the settle left a %s at %d, passed at %q; want the sign-off pass to pass it at h2\n%s", c.name, a.State, a.At, a.PassedHead, encoded(effects))
		}
		current := joinedCurrent(s.Tasks, b, s.Attests)
		started := slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectStartCarriedTask && e.CarriedTask == "b"
		})
		wantState, wantAttempt := TaskPassed, int64(1)
		if c.rejoins {
			wantState, wantAttempt = TaskRunning, 2
		}
		if b.State != wantState || b.Wait != "" || b.JoinAttempt != wantAttempt || !current || started != c.rejoins ||
			headOf(b.JoinedInputs, "a") != "h2" {
			t.Fatalf("%s: after settle got %+v, join current %v; want %s at attempt %d, a pinned at h2 and recheck start %v\n%s",
				c.name, b, current, wantState, wantAttempt, c.rejoins, encoded(effects))
		}
	}
}

func TestAnAgentAvailableJoinsNoStaleTaskAgain(t *testing.T) {
	t.Parallel()
	s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}, {Phase: Accepting, Role: Architect, Claim: owner, Owner: true}},
				At: 2, State: TaskPassed, PassedHead: "h2", JoinedHead: "h2"},
			{ID: "b", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}, At: 1, State: TaskPassed, Needs: []string{"a"},
				PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "a", Head: "h1"}}, JoinAttempt: 1},
		}}
	if joinedCurrent(s.Tasks, s.Tasks[1], s.Attests) {
		t.Fatalf("b's join is current before the event; the state is not the one the targeted re-settle left")
	}
	got, effects := Step(s, NewAgentAvailable(310, s.Generation))
	if b := got.Tasks[1]; b.State != TaskPassed || b.Wait != "" || b.JoinAttempt != 1 {
		t.Fatalf("agent_available changed b to %s waiting %q at join attempt %d; want it left as it was: only the settle joins again\n%s",
			b.State, b.Wait, b.JoinAttempt, encoded(effects))
	}
}

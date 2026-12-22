package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// signOffRefusal is the code and words of the first refusal among effects, "" where none.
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
		unchangedCase("an open Dispatch child refuses the sign-off: the settle changes nothing",
			"the sign-off pass reads no hold, or not OpenChildren", with(signed, openChildren(OpenChild{Key: "LEG-8", Status: "todo"}))),
		unchangedCase("with no sign-off, the acceptance's row holds no completion and nothing moves",
			"the sign-off pass reads no completion of the acceptance's row", with(signed, func(s *State) { s.Rows = s.Rows[:1] })),
		unchangedCase("in a tree that lingers, a signed-off task does not move",
			"the sign-off pass reads no linger", with(signed, func(s *State) { s.Lingers = true })),
		unchangedCase("a task stopped at its acceptance does not move on its sign-off",
			"the sign-off pass reads no task state", with(signed, func(s *State) { s.Tasks[0].State = TaskStopped })),
		unchangedCase("a task whose step at its acceptance waits does not move on its sign-off",
			"the sign-off pass reads no wait", with(signed, func(s *State) { s.Tasks[0].Wait = WaitJoin })),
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

// An acceptance that is the task's first step accepts no step's report (the engine's acceptedReport
// on signoff-joined-head, carried into the core): the sign-off moves the task on to its retro and
// hands on an empty report, telling no notice. Its fault: the sign-off pass leaves an
// acceptance-first task where it stands, as S4's first head did.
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

// A sign-off of a task whose step at its acceptance waits for the join of its needs is refused
// SIGNOFF_JOIN_WAITING before the holds, changing nothing (signoff-joined-head's signOffRefusal,
// carried into the core's judgement). Its control: the same task with no wait is signed off.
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
	// The judgement names the task it refused, also for a call that names none (the engine logs it).
	if refusal, judged := SignOffJudgement(waiting, ""); refusal == nil || refusal.Code != "SIGNOFF_JOIN_WAITING" || judged != "a" {
		t.Fatalf("the judgement of an unnamed sign-off while a's join waits = %+v, task %q; want SIGNOFF_JOIN_WAITING naming a", refusal, judged)
	}
	free := with(waiting, func(s *State) { s.Tasks[0].Wait, s.Beneath = "", nil })
	if _, effects := Step(free, NewSignOff(300, "a")); signOffRefusal(effects) != "" {
		t.Fatalf("the sign-off with no wait was refused %q; want it taken", signOffRefusal(effects))
	}
}

// The route to a sign-off that leaves a join no longer current (CHECK's S4OnMain, 2026-12-20 07:20Z;
// Main's ruling): t implements nothing (a review, then the owner's acceptance), needs u, and joined u
// at h0, its join's head j0 and its joined inputs {u: h0}, as the engine's taskJoined writes them. u
// was returned and runs its implementation again. Event by event: u's implementer reports at j0, so
// u passes at j0 (passAttested), and t's join stays current through its joined head (j0 is u's
// passed head). Then the owner signs t off: the sign-off pass passes t and records h2, the accepted
// review's head, as its passed and joined head, so its join is no longer current. The same event
// joins t again (the sign-off pass re-settles the attestations of the tasks it moved), and t is not
// left passed with a stale join. Its control: the same sign-off where t's joined inputs hold u at j0
// is taken and t stays passed, its join current.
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
		if !joinedCurrent(s.Tasks, s.Tasks[1]) {
			t.Fatalf("%s: after u passed at j0, t's join is not current; the route needs it current through its joined head", c.name)
		}
		s, effects = Step(s, NewSignOff(300, "t"))
		if signOffRefusal(effects) != "" {
			t.Fatalf("%s: the sign-off was refused %q", c.name, signOffRefusal(effects))
		}
		after := s.Tasks[1]
		stale := after.State == TaskPassed && !joinedCurrent(s.Tasks, after)
		rejoined := after.Wait == WaitJoin && after.JoinAttempt == 2
		if stale || rejoined != c.rejoins {
			t.Fatalf("%s: after the sign-off t is %s at %d, waiting %q, join attempt %d, joined head %q, join current %v; want rejoined %v and never passed with a stale join\n%s",
				c.name, after.State, after.At, after.Wait, after.JoinAttempt, after.JoinedHead, joinedCurrent(s.Tasks, after), c.rejoins, encoded(effects))
		}
	}
}

// A task that needs the task the sign-off pass moved is joined again in the same settle (CHECK's
// S4OnMain witness of 2026-12-20 11:55Z, Witnesses/SignOffSettleUnfixed; Main's ruling: the settle
// runs the attestation settle and the sign-off pass until the pass moves nothing). On a plan that
// attests, a implements nothing and needs nothing, its line a review then the owner's acceptance; it
// runs at its acceptance, its review approved at h2, and the owner signed it off. b implements
// nothing, needs a, its line one review; it passed, its join holding a at h1. The settle's first
// attestation pass leaves b, since a still runs; the sign-off pass then passes a at h2, the accepted
// review's head, so b's join no longer holds a's head, and b is joined again in the same settle. The
// targeted re-settle of the moved tasks alone left b passed with a stale join until the next settle.
// Its control: b's join already holds a at h2, so b stays passed, its join current.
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
		stale := b.State == TaskPassed && !joinedCurrent(s.Tasks, b)
		rejoined := b.Wait == WaitJoin && b.JoinAttempt == 2
		if stale || rejoined != c.rejoins {
			t.Fatalf("%s: after the settle b is %s at %d, waiting %q, join attempt %d, join current %v; want rejoined %v and never passed with a stale join\n%s",
				c.name, b.State, b.At, b.Wait, b.JoinAttempt, joinedCurrent(s.Tasks, b), c.rejoins, encoded(effects))
		}
	}
}

// The rest of the fact settles b no more (CHECK's question (1) of 2026-12-20 11:55Z). The engine's
// SettleFact settles each issue once per fact (run_end.go: the key goes into settled before its
// Settle and is never handed to Settle again in that fact) and then hands on the freed agents
// (CoreEvents.AgentAvailable). The core's agent_available event runs the agent's held starts only,
// not the attestation settle. So a b left passed with a stale join, as the targeted re-settle left
// it, stays so through the rest of the fact and waits for the next event that writes the issue.
// This is why the settle itself must run until nothing moves.
func TestAnAgentAvailableJoinsNoStaleTaskAgain(t *testing.T) {
	t.Parallel()
	s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}, {Phase: Accepting, Role: Architect, Claim: owner, Owner: true}},
				At: 2, State: TaskPassed, PassedHead: "h2", JoinedHead: "h2"},
			{ID: "b", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}, At: 1, State: TaskPassed, Needs: []string{"a"},
				PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "a", Head: "h1"}}, JoinAttempt: 1},
		}}
	if joinedCurrent(s.Tasks, s.Tasks[1]) {
		t.Fatalf("b's join is current before the event; the state is not the one the targeted re-settle left")
	}
	got, effects := Step(s, NewAgentAvailable(310, s.Generation))
	if b := got.Tasks[1]; b.State != TaskPassed || b.Wait != "" || b.JoinAttempt != 1 {
		t.Fatalf("agent_available changed b to %s waiting %q at join attempt %d; want it left as it was: only the settle joins again\n%s",
			b.State, b.Wait, b.JoinAttempt, encoded(effects))
	}
}

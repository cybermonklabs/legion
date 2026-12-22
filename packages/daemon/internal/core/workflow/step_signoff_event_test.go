package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The owner's sign-off as an event of the core (EventSignOff), each case matched to the engine's
// test of the same case and to CHECK's SignOffEventCases.lean.

// accepting is atSignOff before the sign-off: the acceptance's row holds no completion.
func accepting() State {
	return with(atSignOff(), func(s *State) { s.Rows = s.Rows[:1] })
}

// signedMoved is accepting once a sign-off at 300 moved task a to its retro: the acceptance's row
// completed at 300, the retro owed to the implementer at entry 1.
func signedMoved() State {
	return with(accepting(), func(s *State) {
		s.Rows = append(s.Rows, Row{Task: "a", Place: 3, Role: Architect, Completed: 300, Commit: "h2"})
		s.Tasks[0].At = 4
		s.Runs = append(s.Runs, run(4, Implementer, cImplementer, 1))
		s.Owed = []Owed{{Effect: 5, Claim: cImplementer, Task: "a", Place: 4, Role: Implementer, Entry: 1}}
		s.LastEffect = 7
	})
}

func signedMovedEffects() []Effect {
	return []Effect{
		// The sign-off's start names the place of the step it accepted, the reviewer's at 2 (Owe.Accepted, S4).
		{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Entry: 1,
			Report: reviewHandoff(), Accepted: 2}},
		openStep(6, "LEG-7/a/4/implementer/1", 5),
		stepEnd(7, StepRecord{Task: "a", Place: 3, Role: Architect, Result: ResultPassed, Commit: "h2"}),
	}
}

// signOffRefused is s once a sign-off was refused with code and words: the effect counter raised and
// the one 409 refusal.
func signOffRefused(s State, code, words string) (State, []Effect) {
	s.LastEffect++
	return s, []Effect{{ID: s.LastEffect, Kind: EffectRefuse, Refuse: Refusal{Status: 409, Code: code, Words: words}}}
}

func TestStepSignOffEvent(t *testing.T) {
	t.Parallel()
	moved := signedMoved()
	outside := "LEG-7 is in phase retro, not accepting; this sign-off changed nothing"
	for _, c := range []sequence{
		{
			name: "a sign-off at the acceptance moves the task to its retro, owed with the reviewer's report, writes the acceptance's " +
				"row completed at the event's time, ends the acceptance's run passed and tells nothing; a second is refused outside accepting",
			control: "the core takes no sign-off event; or the move carries no report; or it tells phase-finished; or the row is not " +
				"written; or the second sign-off moves the task again or changes more than the effect counter",
			start: accepting(),
			steps: []step{
				{NewSignOff(300, "", "h2"), moved, signedMovedEffects()},
				func() step {
					s, e := signOffRefused(moved, "SIGNOFF_OUTSIDE_ACCEPTING", outside)
					return step{NewSignOff(400, "", "stale"), s, e}
				}(),
			},
		},
		{
			name:    "a sign-off naming the task at the acceptance moves it as a sign-off naming none",
			control: "a named task is judged apart from the one at the acceptance",
			start:   accepting(),
			steps:   []step{{NewSignOff(300, "a", "h2"), moved, signedMovedEffects()}},
		},
		{
			name:    "a sign-off of a task at its reviewer's step is refused outside accepting, naming the issue's phase",
			control: "the refusal names no phase, or another than where the issue stands",
			start:   with(accepting(), func(s *State) { s.Tasks[0].At = 2 }),
			steps: []step{func() step {
				s := with(accepting(), func(s *State) { s.Tasks[0].At = 2 })
				next, e := signOffRefused(s, "SIGNOFF_OUTSIDE_ACCEPTING", "LEG-7 is in phase reviewing, not accepting; this sign-off changed nothing")
				return step{NewSignOff(300, "", "stale"), next, e}
			}()},
		},
		{
			name:    "in a tree that lingers the sign-off writes the acceptance's row and moves nothing",
			control: "the sign-off moves the task in a lingering tree, or writes no row",
			start:   with(accepting(), func(s *State) { s.Lingers = true }),
			steps: []step{{NewSignOff(300, "", "h2"), with(accepting(), func(s *State) {
				s.Lingers = true
				s.Rows = append(s.Rows, Row{Task: "a", Place: 3, Role: Architect, Completed: 300, Commit: "h2"})
			}), nil}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.start
			for i, st := range c.steps {
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

func TestStepSignOffRequiresTheAcceptedHead(t *testing.T) {
	t.Parallel()
	const pullHead, joinedHead = "pull-head", "joined-head"
	accept := LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true}
	for _, c := range []struct {
		name     string
		accepted LineStep
		row      Row
		pull     string
		want     string
		wrong    []string
	}{
		{
			name:     "tester commit before the pull request and join",
			accepted: LineStep{Phase: Testing, Role: Tester},
			row:      Row{Commit: "tested-head"},
			pull:     pullHead,
			want:     "tested-head",
			wrong:    []string{"tested", pullHead, joinedHead},
		},
		{
			name:     "approved review head before the reported commit, pull request, and join",
			accepted: LineStep{Phase: Reviewing, Role: Reviewer},
			row:      Row{Commit: "reported-head", Decision: ReviewDecision{State: DecisionApproved, Head: "approved-head"}},
			pull:     pullHead,
			want:     "approved-head",
			wrong:    []string{"reported-head", pullHead, joinedHead},
		},
		{
			name:     "task pull request before the join if the accepted step has no commit",
			accepted: LineStep{Phase: Planning, Role: Planner},
			pull:     pullHead,
			want:     pullHead,
			wrong:    []string{joinedHead},
		},
		{
			name:     "joined head if no accepted step or pull request names a commit",
			accepted: LineStep{Phase: Planning, Role: Planner},
			want:     joinedHead,
			wrong:    []string{"stale"},
		},
		{
			name:     "no joined head fallback for a task that implements",
			accepted: LineStep{Phase: Implementing, Role: Implementer, Implements: true},
			wrong:    []string{joinedHead},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			task := Task{ID: "a", At: 2, State: TaskRunning, Line: []LineStep{c.accepted, accept}, JoinedHead: joinedHead}
			if c.pull != "" {
				task.PullState, task.PullHead = PullRequestOpen, c.pull
			}
			row := c.row
			row.Task, row.Place, row.Role, row.Completed = "a", 1, c.accepted.Role, 200
			start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Tasks: []Task{task},
				Rows: []Row{row}, Runs: []Run{{Task: "a", Place: 2, Role: Architect, Claim: owner}}}
			unchanged := with(start, func(s *State) { s.LastEffect++ })
			for _, commit := range append([]string{""}, c.wrong...) {
				next, effects := Step(start, NewSignOff(300, "a", commit))
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Status != 409 ||
					effects[0].Refuse.Code != "SIGNOFF_HEAD_MISMATCH" || !reflect.DeepEqual(next, unchanged) {
					t.Fatalf("sign-off at %q answered %s and left rows %s; want only a 409 SIGNOFF_HEAD_MISMATCH with no state change but the effect counter",
						commit, encoded(effects), encoded(next.Rows))
				}
			}
			if c.want == "" {
				return
			}
			next, effects := Step(start, NewSignOff(300, "a", c.want))
			if row := rowAt(next.Rows, "a", 2, Architect); row.Commit != c.want || row.Completed != 300 {
				t.Errorf("acceptance row = %+v; want commit %q and completion at 300", row, c.want)
			}
			wantEnd := StepRecord{Task: "a", Place: 2, Role: Architect, Result: ResultPassed, Commit: c.want}
			if len(effects) != 1 || effects[0].Kind != EffectEndStep || effects[0].Step != wantEnd {
				t.Errorf("sign-off answered %s; want only the acceptance's passed end at %q", encoded(effects), c.want)
			}
		})
	}
}

func TestSettleKeepsTheSignOffHeadAfterThePullRequestMoves(t *testing.T) {
	t.Parallel()
	const signedHead = "read-head"
	accept := LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true}
	start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, Lingers: true,
		Tasks: []Task{
			{ID: "a", At: 1, State: TaskDone, Line: implementing(cImplA), PassedHead: "input-head", JoinedHead: "input-head"},
			{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{accept}, Needs: []string{"a"},
				PullState: PullRequestOpen, PullHead: signedHead, JoinedHead: "input-head", JoinedInputs: []Input{{Key: "a", Head: "input-head"}}},
		},
		Runs: []Run{{Task: "b", Place: 1, Role: Architect, Claim: owner}},
	}
	written, effects := Step(start, NewSignOff(300, "b", signedHead))
	row := rowAt(written.Rows, "b", 1, Architect)
	if row.Commit != signedHead || row.Completed != 300 || written.Tasks[1].State != TaskRunning || len(effects) != 0 {
		t.Fatalf("delayed sign-off left task b %s, row %+v and effects %s; want an open run with the sign-off recorded at %q",
			written.Tasks[1].State, row, encoded(effects), signedHead)
	}
	written.Lingers = false
	written.Tasks[1].PullHead = "new-head"
	next, effects := Step(written, NewSettle(400))
	if b := next.Tasks[1]; !stepsPassed(b) || b.PassedHead != signedHead {
		t.Errorf("settle left task b %s, passed at %q; want it passed at the sign-off head %q", b.State, b.PassedHead, signedHead)
	}
	if row := rowAt(next.Rows, "b", 1, Architect); row.Commit != signedHead || row.Completed != 300 {
		t.Errorf("settle left acceptance row %+v; want the sign-off at %q and time 300", row, signedHead)
	}
	wantEnd := StepRecord{Task: "b", Place: 1, Role: Architect, Result: ResultPassed, Commit: signedHead}
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep && e.Step == wantEnd }) {
		t.Errorf("settle answered %s; want the acceptance's passed end at %q", encoded(effects), signedHead)
	}
}

// The issue's wait on open children, task selection, and acceptance holds all precede the
// head check. A refusal changes nothing but the effect counter and emits one 409 refusal.
func TestStepSignOffEventRefusals(t *testing.T) {
	t.Parallel()
	acceptTester := []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Accepting, Role: Architect, Claim: owner, Owner: true},
		{Phase: Testing, Role: Tester, Claim: cTester},
	}
	twoAt := with(accepting(), func(s *State) {
		s.Tasks = []Task{{ID: "a", At: 2, State: TaskRunning, Line: acceptTester}, {ID: "b", At: 2, State: TaskRunning, Line: acceptTester},
			{ID: "c", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "LEG-7/i3", Implements: true}}},
			{ID: "d", State: TaskRunning, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}, Needs: []string{"a", "b", "c"}}}
		s.Runs, s.Rows = nil, nil
	})
	shortLine := []LineStep{signOffLine()[0], signOffLine()[2], signOffLine()[3], signOffLine()[4]}
	todaysLine := []LineStep{signOffLine()[0], {Phase: Testing, Role: Tester, Claim: cTester}, signOffLine()[1], signOffLine()[2],
		signOffLine()[3], signOffLine()[4]}
	child := OpenChild{Key: "LEG-8", Status: "todo"}
	for _, c := range []struct {
		name, task, code string
		s                State
		words            func(string) bool
	}{
		{"an issue beneath the issue still in the workflow", "", signOffChildInWorkflow,
			with(accepting(), func(s *State) { s.Beneath = []string{"LEG-9", "LEG-10"} }),
			func(w string) bool {
				return strings.HasPrefix(w, "LEG-7 is not accepted while these issues beneath it are still in the workflow: LEG-9, LEG-10. ") &&
					strings.Contains(w, "the start it held, a held acceptance as reviewing; otherwise sign off again. ")
			}},
		{"a root resting on the issue's approval", "", signOffRestingRoot,
			with(accepting(), func(s *State) {
				s.Resting = []RestingRoot{{Key: "LEG-20", Steps: []string{"spec"}, Phase: Implementing}}
			}),
			func(w string) bool {
				return w == "LEG-7 is not accepted while these roots that rest on its approval are still in the workflow: LEG-20 (its spec step, in implementing). "+
					"The design-gate step of each rests on an approval of LEG-7, so LEG-7 is accepted after them. Each is a tree of its own: its own architect, or a person, moves it. "+
					"Sign off again once each one is done or out of the workflow"
			}},
		{"an open Dispatch child, the held acceptance going back as reviewing", "", signOffChildOpen,
			with(accepting(), openChildren(child)),
			func(w string) bool {
				return strings.HasPrefix(w, "LEG-7 is not accepted while these Dispatch children of it are open: LEG-8 (todo). ") &&
					strings.Contains(w, "the start it held, a held acceptance as reviewing; otherwise sign off again. ")
			}},
		{"an open Dispatch child on implementer and acceptance, the held acceptance naming no step", "", signOffChildOpen,
			with(accepting(), func(s *State) {
				s.OpenChildren = []OpenChild{child}
				s.Tasks[0].Line, s.Tasks[0].At = shortLine, 2
			}),
			func(w string) bool {
				return strings.Contains(w, "goes back by itself to the start it held; otherwise sign off again. ")
			}},
		{"an open Dispatch child on today's line, the held acceptance going back as testing", "", signOffChildOpen,
			with(accepting(), func(s *State) {
				s.OpenChildren = []OpenChild{child}
				s.Tasks[0].Line, s.Tasks[0].At = todaysLine, 4
			}),
			func(w string) bool {
				return strings.Contains(w, "the start it held, a held acceptance as testing; otherwise sign off again. ")
			}},
		{"the issue waits in awaiting_children on an open child", "", waitingOnChildren,
			with(accepting(), func(s *State) {
				s.OpenChildren = []OpenChild{child}
				s.Tasks[0].At, s.Tasks[0].State = 2, TaskAwaitingChildren
			}),
			func(w string) bool {
				return strings.HasPrefix(w, "LEG-7 waits in awaiting_children on these open Dispatch children of it: LEG-8 (todo). It stands in no phase that sign_off acts on")
			}},
		{"two tasks at their acceptance and no task named", "", "TASK_REQUIRED", twoAt,
			func(w string) bool {
				return w == "tasks a, b of LEG-7 each stand at accepting: name the task with task."
			}},
		{"a named task that stands elsewhere", "c", "TASK_NOT_AT_PHASE", twoAt,
			func(w string) bool { return w == "task c of LEG-7 stands at implementing, not at accepting." }},
		{"a named task the plan does not hold", "z", "TASK_NOT_AT_PHASE", twoAt,
			func(w string) bool { return w == "the plan of LEG-7 holds no task z, so it stands at no accepting." }},
		{"a named task of a run with no plan rows", "a", "TASK_NOT_AT_PHASE",
			with(accepting(), func(s *State) { s.Tasks[0].ID = "" }),
			func(w string) bool {
				return w == "LEG-7 has no plan of tasks in Legion's record, so it has no task a; a call that names no task acts on LEG-7 itself. This call changed nothing."
			}},
		{"an issue whose root waits on a person, its task at no place", "", "SIGNOFF_OUTSIDE_ACCEPTING",
			with(accepting(), func(s *State) { s.Tasks[0].At, s.AwaitingPerson = 0, true }),
			func(w string) bool {
				return w == "LEG-7 is in phase awaiting_person, not accepting; this sign-off changed nothing"
			}},
		{"an issue whose own state is verifying over its done task", "", "SIGNOFF_OUTSIDE_ACCEPTING",
			with(accepting(), func(s *State) { s.Tasks[0].State, s.OwnState = TaskDone, "verifying" }),
			func(w string) bool {
				return w == "LEG-7 is in phase verifying, not accepting; this sign-off changed nothing"
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			next, effects := Step(c.s, NewSignOff(300, c.task, "stale"))
			want := with(c.s, func(s *State) { s.LastEffect++ })
			if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Status != 409 || effects[0].Refuse.Code != c.code ||
				!c.words(effects[0].Refuse.Words) || !reflect.DeepEqual(next, want) {
				t.Fatalf("the sign-off answered %s and left\n%s\nwant one 409 refusal %s with its words, and only the effect counter raised",
					encoded(effects), encoded(next), c.code)
			}
		})
	}
}

// A sign-off moves the task it accepts and leaves every other: of two tasks at their acceptance the
// one it names moves to its tester; of one at its acceptance and one at its implementer the one at
// the acceptance moves; an acceptance before a reviewer moves the task to its reviewer. On an
// attesting plan, where the task waits at its acceptance for its attestation on a line with no merge,
// the sign-off writes the row, and the attestation settle of the same step (each round settles the
// sign-offs, then the attestations) moves the task to its retro, owing it there, ending the
// acceptance's run passed and telling no notice; a settle after it changes nothing. Its control: on
// the default steps' line, which merges, the merge's gate stays held: the sign-off writes the row, the attestation
// settle asks the ancestry read the gate waits for, and the task stays waiting at its acceptance, with no start owed
// and no merger started.
func TestStepSignOffEventMoves(t *testing.T) {
	t.Parallel()
	acceptTester := acceptTesterLine()
	places := func(s State) []int64 {
		var at []int64
		for _, t := range s.Tasks {
			at = append(at, t.At)
		}
		return at
	}
	two := with(accepting(), func(s *State) {
		s.Tasks = []Task{{ID: "a", At: 2, State: TaskRunning, Line: acceptTester}, {ID: "b", At: 2, State: TaskRunning, Line: acceptTester}}
		s.Runs, s.Rows = nil, nil
		s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestOpen, "h2"
	})
	if next, _ := Step(two, NewSignOff(300, "a", "h2")); !slices.Equal(places(next), []int64{3, 2}) {
		t.Errorf("the sign-off of a left the tasks at %v, want a at its tester, 3, and b at its acceptance, 2", places(next))
	}
	oneOfTwo := with(two, func(s *State) { s.Tasks[1].At = 1 })
	if next, _ := Step(oneOfTwo, NewSignOff(300, "", "h2")); !slices.Equal(places(next), []int64{3, 1}) {
		t.Errorf("the sign-off naming no task left the tasks at %v, want a at its tester, 3, and b at its implementer, 1", places(next))
	}
	beforeReviewer := with(accepting(), func(s *State) {
		s.Tasks[0].Line, s.Tasks[0].At = []LineStep{acceptTester[0], acceptTester[1], {Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}, 2
		s.Runs, s.Rows = nil, nil
		s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestOpen, "h2"
	})
	if next, effects := Step(beforeReviewer, NewSignOff(300, "", "h2")); next.Tasks[0].At != 3 || len(effects) == 0 || effects[0].Owe.Role != Reviewer {
		t.Errorf("the sign-off of an acceptance before a reviewer left the task at %d and answered %s, want it owed to its reviewer at 3",
			next.Tasks[0].At, encoded(effects))
	}
	attesting := with(accepting(), func(s *State) {
		s.Attests = true
		s.Tasks[0].Line, s.Tasks[0].Wait = signOffLine()[:4], WaitAttestation
	})
	signed := Row{Task: "a", Place: 3, Role: Architect, Completed: 300, Commit: "h2"}
	moved := with(attesting, func(s *State) {
		s.Rows = append(s.Rows, signed)
		s.Tasks[0].At, s.Tasks[0].Wait = 4, ""
		s.Runs = append(s.Runs, run(4, Implementer, cImplementer, 1))
		s.Owed = []Owed{{Effect: 5, Claim: cImplementer, Task: "a", Place: 4, Role: Implementer, Entry: 1}}
		s.LastEffect = 7
	})
	movedEffects := []Effect{
		{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Entry: 1,
			Report: Handoff{Role: Architect, Head: "h2"}, Accepted: 2}},
		openStep(6, "LEG-7/a/4/implementer/1", 5),
		stepEnd(7, StepRecord{Task: "a", Place: 3, Role: Architect, Result: ResultPassed, Commit: "h2"}),
	}
	written, effects := Step(attesting, NewSignOff(300, "", "h2"))
	if !reflect.DeepEqual(written, moved) || !reflect.DeepEqual(effects, movedEffects) {
		t.Fatalf("the sign-off on an attesting plan with no merge answered %s and left\n%s\nwant the row written, the task at its retro (4) owed there, "+
			"the acceptance's run ended passed and no notice:\n%s\n%s", encoded(effects), encoded(written), encoded(movedEffects), encoded(moved))
	}
	if settled, effects := Step(written, NewSettle(400)); !reflect.DeepEqual(settled, written) || len(effects) != 0 {
		t.Errorf("the settle after the attesting sign-off answered %s and left\n%s\nwant nothing changed", encoded(effects), encoded(settled))
	}
	held := with(attesting, func(s *State) { s.Tasks[0].Line = signOffLine() })
	heldSigned := with(held, func(s *State) {
		s.Rows = append(s.Rows, signed)
		s.LastEffect = 5
	})
	heldEffects := []Effect{{ID: 5, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "a", Position: 3}}}
	if got, effects := Step(held, NewSignOff(300, "", "h2")); !reflect.DeepEqual(got, heldSigned) || !reflect.DeepEqual(effects, heldEffects) {
		t.Errorf("the sign-off on an attesting plan whose merge's gate is held answered %s and left\n%s\nwant the row written, the gate's "+
			"ancestry read asked, the task still waiting at its acceptance (3), no start owed and no merger started:\n%s\n%s",
			encoded(effects), encoded(got), encoded(heldEffects), encoded(heldSigned))
	}
}

// One round of the settle runs the owner's sign-off pass, then the pass of the attestations
// (settleAttestations): where one settle holds both a task signed off at its acceptance and a task
// whose attestation move is due, the sign-off's move comes first. On an attesting plan with no
// merge, task a stands signed off at its acceptance and task b waits there for its attestation, its
// acceptance's row completed: the settle moves a to its retro, owing its implementer the retro,
// then b, whose start waits for that implementer, busy with a's retro; a settle after it changes
// nothing. Its fault: a round that settles the attestations first owes b's retro first and holds
// a's for the implementer.
func TestARoundMovesTheSignedOffTaskBeforeTheAttestationMove(t *testing.T) {
	t.Parallel()
	line := signOffLine()[:4]
	ofB := func(r Row) Row {
		r.Task = "b"
		return r
	}
	reviewed := reviewedRow(DecisionApproved, "h2")
	reviewed.Place = 2
	accepted := Row{Task: "a", Place: 3, Role: Architect, Completed: 200}
	both := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 200, LastEffect: 4, Attests: true,
		Tasks: []Task{
			{ID: "a", Line: line, At: 3, State: TaskRunning},
			{ID: "b", Line: line, At: 3, State: TaskRunning, Wait: WaitAttestation},
		},
		Runs: []Run{
			run(2, Reviewer, cReviewer, 1), {Task: "a", Place: 3, Role: Architect, Claim: owner},
			{Task: "b", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}, {Task: "b", Place: 3, Role: Architect, Claim: owner},
		},
		Rows: []Row{reviewed, accepted, ofB(reviewed), ofB(accepted)},
	}
	want := []Effect{
		{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Entry: 1,
			Report: reviewHandoff(), Accepted: 2}},
		openStep(6, "LEG-7/a/4/implementer/1", 5),
		stepEnd(7, StepRecord{Task: "a", Place: 3, Role: Architect, Result: ResultPassed}),
		{ID: 8, Kind: EffectAwaitAgent, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "b", Place: 4, Phase: Retro,
			Report: Handoff{Role: Architect}, Accepted: 2}, AgentWait: AgentWaitIdentity{Generation: 3, Since: 300, ClaimAgent: cImplementer}},
		{ID: 9, Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: "LEG-7/b/4/implementer/agent-wait", Episode: 8, Owner: owner,
			WorkLimit: core.StartBound}},
		stepEnd(10, StepRecord{Task: "b", Place: 3, Role: Architect, Result: ResultPassed}),
	}
	settled, effects := Step(both, NewSettle(300))
	if !reflect.DeepEqual(effects, want) || settled.Tasks[0].At != 4 || settled.Tasks[1].At != 4 ||
		settled.Tasks[0].Wait != "" || settled.Tasks[1].Wait != WaitAgent {
		t.Fatalf("the settle answered %s and left the tasks\n%s\nwant a's sign-off move, then b's attestation move, both at their "+
			"retro, 4, b waiting for the implementer:\n%s", encoded(effects), encoded(settled.Tasks), encoded(want))
	}
	if again, effects := Step(settled, NewSettle(400)); !reflect.DeepEqual(again, settled) || len(effects) != 0 {
		t.Errorf("the settle after it answered %s and left\n%s\nwant nothing changed", encoded(effects), encoded(again))
	}
}

func TestAWorkerReportCannotCompleteItsAcceptance(t *testing.T) {
	t.Parallel()
	s, report := workerAcceptanceReport()
	site, found := ReportSiteOf(s, report)
	if !found || site.Place != 3 || site.Row.Task != "a" || site.Row.Place != 3 {
		t.Fatalf("report site = %+v, found %t; want task a's active acceptance at place 3", site, found)
	}
	checkAcceptanceReportRefused(t, s, report)
}

func TestAWorkerReportCannotCompleteAnotherTasksAcceptance(t *testing.T) {
	t.Parallel()
	for _, recordedPhase := range []Phase{Accepting, Reviewing} {
		t.Run(string(recordedPhase), func(t *testing.T) {
			s, report := workerAcceptanceReport()
			// The prior run's phase can differ from the phase on the current line. Its role
			// has no place on the reporting task, so the destination uses the other task.
			s.Runs[1].Phase = recordedPhase
			s.Tasks = append(s.Tasks, Task{ID: "b", At: 1, State: TaskRunning, Line: implementing(cImplB)})
			report.Task = "b"
			site, found := ReportSiteOf(s, report)
			if !found || s.Tasks[site.Task].ID != "b" || site.Place != 0 || site.Row.Task != "a" || site.Row.Place != 3 {
				t.Fatalf("report site = %+v, found %t; want task b with no role place, resolving to task a's acceptance", site, found)
			}
			if phase := reportedPhase(s, report, Implementing); phase != recordedPhase {
				t.Fatalf("report reads phase %q, want the run's recorded %q", phase, recordedPhase)
			}
			checkAcceptanceReportRefused(t, s, report)
		})
	}
}

func workerAcceptanceReport() (State, Report) {
	const role, worker = "acceptance", "acceptance-worker"
	s := accepting()
	// Public plan admission refuses an acceptance without the owner key. A stored line can
	// still present this shape; a completed worker row must not become a sign-off.
	s.Tasks[0].Line[2] = LineStep{Phase: Accepting, Role: role, Claim: worker}
	s.Runs[1] = Run{Task: "a", Place: 3, Phase: Accepting, Role: role, Claim: worker, Entry: 1, Given: true}
	return s, Report{Key: "worker-acceptance", Task: "a", Role: role, Claim: worker, Generation: 3, Serving: 3,
		Entry: 1, Verdict: VerdictPass}
}

func checkAcceptanceReportRefused(t *testing.T, s State, report Report) {
	t.Helper()
	got, effects := Step(s, NewReport(300, report))
	want, wantEffects := signOffRefused(s, "ACCEPTANCE_IS_SIGN_OFF", signOffWords(s.Issue))
	want.Applied = []Applied{{Key: report.Key}}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(effects, wantEffects) {
		t.Fatalf("worker report left tasks %s, rows %s and effects %s; want the acceptance and all starts unchanged and only %s",
			encoded(got.Tasks), encoded(got.Rows), encoded(effects), encoded(wantEffects))
	}
}

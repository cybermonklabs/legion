package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
)

const (
	olLinter   = "LEG-7/linter"
	olChecker2 = "LEG-7/checker-2"
	olLinter2  = "LEG-7/linter-2"
)

func olLine() []LineStep {
	return []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
		{Phase: StepPhase, Role: "checker", Claim: cChecker},
		{Phase: StepPhase, Role: "linter", Claim: olLinter},
	}
}

func olAt(at int64, runs []Run, owed ...Owed) State {
	s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []Task{{ID: "a", Line: olLine(), At: at, State: TaskRunning}}, Runs: runs, Owed: owed}
	for _, o := range owed {
		s.LastEffect = max(s.LastEffect, o.Effect)
	}
	return s
}

func olRun(task string, place int64, role, claim string, entry int64) Run {
	return Run{Task: task, Place: place, Role: role, Claim: claim, Entry: entry, Given: true}
}

func olOwed(effect core.EffectID, claim, role string, place, entry int64) Owed {
	return Owed{Effect: effect, Claim: claim, Task: "a", Place: place, Role: role, Entry: entry}
}

func olReport(key, claim, role, task string, entry int64, verdict, summary string, returnTo int64) Report {
	return Report{Key: key, Claim: claim, Role: role, Task: task, Generation: 3, Serving: 3, Entry: entry,
		Commit: "h2", Verdict: verdict, Summary: summary, ReturnTo: returnTo}
}

func olTwo() State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{{Phase: StepPhase, Role: "checker", Claim: cChecker}, {Phase: StepPhase, Role: "linter", Claim: olLinter}},
				At: 1, State: TaskRunning, Pass: 1},
			{ID: "b", Line: []LineStep{{Phase: StepPhase, Role: "checker", Claim: olChecker2}, {Phase: StepPhase, Role: "linter", Claim: olLinter2}},
				At: 2, State: TaskRunning},
		},
		Runs: []Run{
			olRun("a", 1, "checker", cChecker, 1), olRun("a", 2, "linter", olLinter, 1),
			olRun("b", 1, "checker", olChecker2, 2), olRun("b", 2, "linter", olLinter2, 2),
		},
	}
}

func olRefused() State {
	return with(olTwo(), func(s *State) {
		s.Owed = []Owed{olOwed(1, cChecker, "checker", 1, 3)}
		s.LastEffect = 1
	})
}

func olHeld() State {
	return with(olTwo(), func(s *State) {
		s.Tasks[0].Line[0].Agent, s.Tasks[1].Line[1].Agent = "k", "k"
		s.Tasks[0].Wait = WaitAgent
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 1, Role: "checker", Claim: cChecker, Agent: "k", Since: 150,
			Episode: 1, Start: Owe{Claim: cChecker, Role: "checker", Task: "a", Place: 1, Phase: StepPhase, MovedBack: true}}}
		s.LastEffect = 1
	})
}

func olOwedLinter(id core.EffectID, report Handoff) []Effect {
	return []Effect{
		{ID: id, Kind: EffectOweTask, Owe: Owe{Claim: olLinter, Role: "linter", Task: "a", Place: 3, Phase: StepPhase, Entry: 1, Report: report}},
		openStep(id+1, "LEG-7/a/3/linter/1", int64(id)),
	}
}

type olCase struct {
	name    string
	start   State
	report  Report
	effects []Effect
	whole   *State
	owed    []Owed
	task    string
	at      int64
	state   TaskState
	pass    int64
}

func olCases() []olCase {
	checked := Handoff{Role: "checker", Head: "h2", Verdict: VerdictPass, Summary: "checked"}
	linted := Handoff{Role: "linter", Head: "h2", Verdict: VerdictFail, Summary: "linted"}
	impl := olRun("a", 1, Implementer, cImplementer, 1)
	checkerTwice := olAt(2, []Run{impl, olRun("a", 2, "checker", cChecker, 1), olRun("a", 2, "checker", cChecker, 2)},
		olOwed(1, cChecker, "checker", 2, 1), olOwed(2, cChecker, "checker", 2, 2))
	linterTwice := olAt(3, []Run{impl, olRun("a", 2, "checker", cChecker, 1), olRun("a", 3, "linter", olLinter, 1),
		olRun("a", 3, "linter", olLinter, 2)}, olOwed(1, olLinter, "linter", 3, 1), olOwed(2, olLinter, "linter", 3, 2))
	ownPlace := with(linterTwice, func(s *State) {
		s.Tasks[0].Line, s.Tasks[0].At = olLine()[1:], 2
		s.Runs = []Run{olRun("a", 1, "checker", cChecker, 1), olRun("a", 2, "linter", olLinter, 1), olRun("a", 2, "linter", olLinter, 2)}
		s.Owed = []Owed{olOwed(1, olLinter, "linter", 2, 1), olOwed(2, olLinter, "linter", 2, 2)}
	})
	inputAt2 := with(integrationOverDone(TaskDone), func(s *State) {
		s.Tasks[0].Line = append(implementing(cImplA), LineStep{Phase: StepPhase, Role: "checker", Claim: cChecker})
		s.Tasks[0].At = 2
		s.Runs = []Run{s.Runs[0], olRun("a", 2, "checker", cChecker, 1), s.Runs[1], s.Runs[2]}
		s.Owed = []Owed{olOwed(1, cChecker, "checker", 2, 1)}
		s.LastEffect = 1
	})
	superseded := olAt(2, []Run{impl, olRun("a", 2, "checker", cChecker, 1)}, olOwed(1, cChecker, "checker", 2, 2))
	const supersededWords = "LEG-7 owes the checker's step of phase step a start at entry 2, above the entry 1 of the run this completion is read " +
		"against: that run is superseded, and the start that supersedes it has not run, so this completion reports no step that stands. " +
		"Nothing was recorded; end this turn without completing and tell the architect"
	const notCurrent = "the checker does not run phase step of LEG-7; this completion changed nothing"
	lateChecker2 := olReport("checker-2-again", olChecker2, "checker", "b", 2, VerdictPass, "checked again", 0)
	bAhead := olReport("checker-b-ahead", olChecker2, "checker", "b", 3, VerdictPass, "checked ahead", 0)
	const bAheadWords = "this completion is of entry 3 of phase step of LEG-7, and the checker's phases row is on entry 2: the daemon " +
		"raises that entry in the transaction that composes the entry's task, so no task it hands out carries an entry above it. " +
		"Nothing was recorded; end this turn without completing and tell the architect"
	const bNotCurrentStep = "the checker's completion is not of the run of step 2 of task b of LEG-7, where the task stands; " +
		"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself"
	refusedUnspent := func(s State) *State {
		w := with(s, func(w *State) { w.LastEffect++ })
		return &w
	}
	withRun := with(olRefused(), func(s *State) {
		s.Runs = []Run{s.Runs[0], {Task: "a", Place: 1, Role: "checker", Claim: cChecker, Entry: 3, MovedBack: true, Given: true}, s.Runs[1], s.Runs[2], s.Runs[3]}
	})
	carried := with(olTwo(), func(s *State) {
		s.Tasks[0].Pass = 0
		s.Runs = s.Runs[2:]
	})

	return []olCase{
		{
			name:   "a move on moots the start still owed at the place it leaves",
			start:  checkerTwice,
			report: olReport("checker-2", cChecker, "checker", "a", 2, VerdictPass, "checked", 0),
			effects: append(append([]Effect{
				closeStep(3, "LEG-7/a/2/checker/2", 2, core.Advanced),
				mootStep(4, "LEG-7/a/2/checker/1", 1, core.NoLongerWanted),
			}, olOwedLinter(5, checked)...),
				finished(7, "a", 2, "checker", StepPhase, "checked", VerdictPass),
				stepEnd(8, StepRecord{Task: "a", Place: 2, Role: "checker", Claim: cChecker, Entry: 2, Result: ResultPassed, Commit: "h2"})),
			owed: []Owed{{Effect: 5, Claim: olLinter, Task: "a", Place: 3, Role: "linter", Entry: 1}},
			task: "a", at: 3, state: TaskRunning,
		},
		{
			name:   "a return to another place moots the start still owed at the place it leaves",
			start:  linterTwice,
			report: olReport("linter-2-fail", olLinter, "linter", "a", 2, VerdictFail, "linted", 2),
			effects: []Effect{
				closeStep(3, "LEG-7/a/3/linter/2", 2, core.Advanced),
				mootStep(4, "LEG-7/a/3/linter/1", 1, core.NoLongerWanted),
				{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: cChecker, Role: "checker", Task: "a", Place: 2, Phase: StepPhase, Entry: 2, MovedBack: true, Report: linted}},
				openStep(6, "LEG-7/a/2/checker/2", 5),
				finished(7, "a", 3, "linter", StepPhase, "linted", VerdictFail),
				stepEnd(8, StepRecord{Task: "a", Place: 3, Role: "linter", Claim: olLinter, Entry: 2, Result: ResultFailed, ReturnedTo: 2, Commit: "h2"}),
			},
			owed: []Owed{{Effect: 5, Claim: cChecker, Task: "a", Place: 2, Role: "checker", Entry: 2}},
			task: "a", at: 2, state: TaskRunning, pass: 1,
		},
		{
			name:   "control: a return to its own place moots that start by its new entry, entry_superseded, as today",
			start:  ownPlace,
			report: olReport("linter-2-fail", olLinter, "linter", "a", 2, VerdictFail, "linted", 0),
			effects: []Effect{
				closeStep(3, "LEG-7/a/2/linter/2", 2, core.Advanced),
				mootStep(4, "LEG-7/a/2/linter/1", 1, core.EntrySuperseded),
				{ID: 5, Kind: EffectOweTask, Owe: Owe{Claim: olLinter, Role: "linter", Task: "a", Place: 2, Phase: StepPhase, Entry: 3, MovedBack: true, Report: linted}},
				openStep(6, "LEG-7/a/2/linter/3", 5),
				finished(7, "a", 2, "linter", StepPhase, "linted", VerdictFail),
				stepEnd(8, StepRecord{Task: "a", Place: 2, Role: "linter", Claim: olLinter, Entry: 2, Result: ResultFailed, ReturnedTo: 2, Commit: "h2"}),
			},
			owed: []Owed{{Effect: 5, Claim: olLinter, Task: "a", Place: 2, Role: "linter", Entry: 3}},
			task: "a", at: 2, state: TaskRunning, pass: 1,
		},
		{
			name:   "an input's return moots the start still owed at its old place",
			start:  inputAt2,
			report: failsA(),
			effects: []Effect{
				mootStep(2, "LEG-7/a/2/checker/1", 1, core.NoLongerWanted),
				{ID: 3, Kind: EffectOweTask, Owe: Owe{Claim: cImplA, Role: Implementer, Task: "a", Place: 1, Phase: Implementing, Entry: 2, MovedBack: true,
					Report: Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "t1", Verdict: VerdictFail, Summary: "tests fail", Body: failBody,
						Record: "rec-t"},
					Failed: FailedInput{Task: "t", Place: 1, Input: "a", Head: "a1"}}},
				openStep(4, "LEG-7/a/1/implementer/2", 3),
				stepEnd(5, StepRecord{Task: "t", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, Record: "rec-t", Commit: "t1"}),
			},
			owed: []Owed{{Effect: 3, Claim: cImplA, Task: "a", Place: 1, Role: Implementer, Entry: 2}},
			task: "a", at: 1, state: TaskRunning, pass: 1,
		},
		{
			name:   "a finish past the last place moots the start still owed there",
			start:  linterTwice,
			report: olReport("linter-2-pass", olLinter, "linter", "a", 2, VerdictPass, "linted", 0),
			effects: []Effect{
				closeStep(3, "LEG-7/a/3/linter/2", 2, core.Advanced),
				mootStep(4, "LEG-7/a/3/linter/1", 1, core.NoLongerWanted),
				finished(5, "a", 3, "linter", StepPhase, "linted", VerdictPass),
				stepEnd(6, StepRecord{Task: "a", Place: 3, Role: "linter", Claim: olLinter, Entry: 2, Result: ResultPassed, Commit: "h2"}),
			},
			task: "a", at: 3, state: TaskDone,
		},
		{
			name:    "a report of a run that a start owed above it supersedes is refused HANDOFF_RUN_SUPERSEDED, unspent",
			start:   superseded,
			report:  olReport("checker-1-again", cChecker, "checker", "a", 1, VerdictPass, "checked", 0),
			effects: []Effect{refuse(2, 409, "HANDOFF_RUN_SUPERSEDED", supersededWords)},
			whole:   refusedUnspent(superseded),
		},
		{
			name:    "a report of no entry read against that run is refused alike",
			start:   superseded,
			report:  olReport("checker-0-again", cChecker, "checker", "a", 0, VerdictPass, "checked", 0),
			effects: []Effect{refuse(2, 409, "HANDOFF_RUN_SUPERSEDED", supersededWords)},
			whole:   refusedUnspent(superseded),
		},
		{
			name:    "(iii) b's checker's report beside a's refused start is of another step of b: refused HANDOFF_NOT_CURRENT_STEP, unspent",
			start:   olRefused(),
			report:  lateChecker2,
			effects: []Effect{refuse(2, 409, "HANDOFF_NOT_CURRENT_STEP", bNotCurrentStep)},
			whole:   refusedUnspent(olRefused()),
		},
		{
			name:    "(iii) b's checker's report beside a's held start is of another step of b: refused HANDOFF_NOT_CURRENT_STEP, unspent",
			start:   olHeld(),
			report:  lateChecker2,
			effects: []Effect{refuse(2, 409, "HANDOFF_NOT_CURRENT_STEP", bNotCurrentStep)},
			whole:   refusedUnspent(olHeld()),
		},
		{
			name:    "(iii) b's checker's report beside a running its step is of another step of b: refused HANDOFF_NOT_CURRENT_STEP, unspent",
			start:   withRun,
			report:  lateChecker2,
			effects: []Effect{refuse(2, 409, "HANDOFF_NOT_CURRENT_STEP", bNotCurrentStep)},
			whole:   refusedUnspent(withRun),
		},
		{
			name:    "(iii) b's checker's report beside a carried task is of another step of b: refused HANDOFF_NOT_CURRENT_STEP, unspent",
			start:   carried,
			report:  lateChecker2,
			effects: []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_STEP", bNotCurrentStep)},
			whole:   refusedUnspent(carried),
		},
		{
			name:    "rule 8a: a report above a held start's run is refused HANDOFF_NOT_CURRENT_PHASE, unspent, owing nothing",
			start:   olHeld(),
			report:  olReport("checker-a-ahead", cChecker, "checker", "a", 2, VerdictPass, "checked", 0),
			effects: []Effect{refuse(2, 409, "HANDOFF_NOT_CURRENT_PHASE", notCurrent)},
			whole:   refusedUnspent(olHeld()),
		},
		{
			name:    "(iii) rule 8: a report of another entry where only a refused start stands at its role is refused HANDOFF_NOT_CURRENT_PHASE, unspent",
			start:   olRefused(),
			report:  bAhead,
			effects: []Effect{refuse(2, 409, "HANDOFF_NOT_CURRENT_PHASE", notCurrent)},
			whole:   refusedUnspent(olRefused()),
		},
		{
			name:    "(iii) rule 8 control: a task with its run makes its role run: the entry above is refused HANDOFF_STALE_ENTRY",
			start:   withRun,
			report:  bAhead,
			effects: []Effect{refuse(2, 409, "HANDOFF_STALE_ENTRY", bAheadWords)},
			whole:   refusedUnspent(withRun),
		},
		{
			name:    "(iii) rule 8 control: a carried task with no run and nothing owed makes its role run",
			start:   carried,
			report:  bAhead,
			effects: []Effect{refuse(1, 409, "HANDOFF_STALE_ENTRY", bAheadWords)},
			whole:   refusedUnspent(carried),
		},
	}
}

func olKinds(effects []Effect) []string {
	kinds := make([]string, 0, len(effects))
	for _, e := range effects {
		switch e.Kind {
		case EffectRefuse:
			kinds = append(kinds, fmt.Sprintf("refuse %d %s", e.Refuse.Status, e.Refuse.Code))
		case EffectMoot:
			kinds = append(kinds, fmt.Sprintf("moot %s by %s", e.Moot.Subject, e.Moot.By))
		default:
			kinds = append(kinds, string(e.Kind))
		}
	}
	return kinds
}

func TestOweLeavesPlaceTable(t *testing.T) {
	t.Parallel()
	for _, c := range olCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			given := clone(c.start)
			got, effects := Step(c.start, NewReport(200, c.report))
			if !reflect.DeepEqual(c.start, given) {
				t.Fatalf("the report changed the state Step was given")
			}
			if !reflect.DeepEqual(effects, c.effects) {
				t.Errorf("the report emitted %q, want %q:\n%s\nwant\n%s", olKinds(effects), olKinds(c.effects), encoded(effects), encoded(c.effects))
			}
			if c.whole != nil {
				if !reflect.DeepEqual(got, *c.whole) {
					t.Errorf("the refusal left the state\n%s\nwant\n%s", encoded(got), encoded(*c.whole))
				}
				return
			}
			if !reflect.DeepEqual(got.Owed, c.owed) {
				t.Errorf("Owed after the report = %s, want %s", encoded(got.Owed), encoded(c.owed))
			}
			if x := taskIn(t, got, c.task); x.At != c.at || x.State != c.state || x.Pass != c.pass {
				t.Errorf("task %s after the report is %s at place %d, pass %d; want %s at place %d, pass %d",
					c.task, x.State, x.At, x.Pass, c.state, c.at, c.pass)
			}
		})
	}
}

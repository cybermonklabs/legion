package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestTesting(t *testing.T) {
	t.Parallel()
	for _, c := range testingSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				s = c.before(i, s)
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

const (
	cTester2 = "LEG-7/tester-2"

	failedWords = "these checks do not pass at h2: unit: no (failed)"
	boundWords  = "at the bound of its wait the move still holds the task in testing, and nothing moves it until the wait ends: "
)

func yes(check string) CheckState { return CheckState{Check: check, State: stateYes} }

func no(check, reason string) CheckState {
	return CheckState{Check: check, State: "no", Reason: reason}
}

// ciNotEnded is check's state with no result, run by the CI job of case unit, which has not ended
// at the head.
func ciNotEnded(check string) CheckState {
	return CheckState{Check: check, State: "unknown", Reason: reasonNoResult, CICase: "unit"}
}

// statesHeld is what the record holds of task's check states at head in o/r: whether it holds every
// state event through the report's serial (fence), and the head's set, checks (nil for none held),
// with states, sorted by check.
func statesHeld(task, head string, fence bool, checks []string, states ...CheckState) TestedStates {
	return TestedStates{Task: task, Repo: "o/r", Head: head, FenceReached: fence, SetKnown: checks != nil, Checks: checks, States: states}
}

// statesTesting is atTesting with task a's own pull request, o/r#7, open at h2, and tested the check
// states the record holds.
func statesTesting(tested ...TestedStates) State {
	return with(atTesting(), func(s *State) {
		s.PullRequest.Repo, s.PullRequest.Number, s.PullRequest.Task = "o/r", 7, "a"
		s.Tasks[0].PullState, s.Tasks[0].PullHead, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = PullRequestOpen, "h2", "o/r", 7
		s.Tested = tested
	})
}

// statesReport is the tester's pass at h2 whose test record carries serial, changed by change.
func statesReport(serial int64, change func(*Report)) Report {
	r := testerReport(func(r *Report) { r.Key, r.Serial, r.SerialKnown = "tester-states", serial, true })
	if change != nil {
		change(&r)
	}
	return r
}

// statesRow is the tester's row at place 3 of task a once r, a report on a serial record, is taken
// at at: no verdict, and r's serial, return and the head the states are read at.
func statesRow(r Report, at core.Time, head string) Row {
	return Row{Task: "a", Place: 3, Role: Tester, Claim: r.Claim, Commit: r.Commit, Summary: r.Summary, Record: r.Record, Version: r.Version,
		Report: r.Body, Session: r.Session, Completed: at, FailedTasks: r.FailedTasks, Serial: r.Serial, SerialKnown: true, ReturnTo: r.ReturnTo,
		TestedHead: head}
}

// waitingOn is start once r, taken at 200 at head, emitted effects up to last and left its task
// waiting in testing.
func waitingOn(start State, r Report, head string, last core.EffectID) State {
	return with(start, func(s *State) {
		s.Applied = append(s.Applied, Applied{Key: r.Key, Report: r.Body})
		s.Rows = append(s.Rows, statesRow(r, 200, head))
		s.MovedAt = 200
		s.LastEffect = last
	})
}

// lastAt is s with its last effect id last.
func lastAt(s State, last core.EffectID) State {
	return with(s, func(s *State) { s.LastEffect = last })
}

// boundTold is s once a wait's bound told the owner of task a's report, taken at 200 on the
// tester's entry 1, with its last effect id last: the mark that keeps the bound from telling again,
// and that report's bound no longer pending, since its timer fired.
func boundTold(s State, last core.EffectID) State {
	return with(fired(s), func(s *State) {
		s.Told = putTold(s.Told, Told{Kind: ToldTestingBound, Key: "LEG-7:3:a:200"})
		s.LastEffect = last
	})
}

// pending is s with w's bound pending, as the report whose move asked it leaves it.
func pending(s State, w TestingWait) State {
	return with(s, func(s *State) { s.WaitBounds = append(slices.Clone(s.WaitBounds), w) })
}

// fired is s once the bound of task a's report, taken at 200 on the tester's entry 1, arrived:
// whatever it decides, that bound is pending no more.
func fired(s State) State {
	return with(s, func(s *State) {
		s.WaitBounds = slices.DeleteFunc(slices.Clone(s.WaitBounds), func(w TestingWait) bool {
			return w.Task == "a" && w.Entry == 1 && w.Completed == 200
		})
	})
}

// waitOf names the report of task a's tester run of entry 1, taken at 200 on rec-test with serial,
// at h2, of o/r#7.
func waitOf(serial int64) TestingWait {
	return TestingWait{Task: "a", Entry: 1, Completed: 200, Record: "rec-test", Serial: serial, Tested: "h2", Repo: "o/r", Number: 7}
}

// laterRun is s with a later run of task a's tester step started (entry 2), as the agent's next
// hand-off at the step starts one: the row of the report that waits stands as it was.
func laterRun(s State) State {
	return with(s, func(s *State) {
		s.Runs = slices.Clone(s.Runs)
		for i, r := range s.Runs {
			if r.Task == "a" && r.Place == 3 && r.Role == Tester {
				s.Runs[i].Entry = 2
			}
		}
	})
}

func readTested(id core.EffectID, w TestingWait) Effect {
	return Effect{ID: id, Kind: EffectReadTestedHead, Wait: w}
}

func waitBound(id core.EffectID, w TestingWait) Effect {
	return Effect{ID: id, Kind: EffectWaitBound, Wait: w}
}

// waitTold is the tester's phase-finished notice of task a's wait at head: what it waits for, the
// checks it waits on, and why.
func waitTold(id core.EffectID, summary, head, waitsFor, why string, waiting ...string) Effect {
	return Effect{ID: id, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "a", Place: 3, Role: Tester,
		Phase: Testing, Summary: summary, Why: why, Head: head, WaitsFor: waitsFor, Waiting: waiting}}
}

// statesHandoff is the tester's report as a move carries it from a row that holds no verdict.
func statesHandoff(summary, body string) Handoff {
	return testHandoff("", summary, body)
}

// movedOn is start once a states pass at at moved task a on to its reviewer, from effect id.
func movedOn(start State, at core.Time, id core.EffectID) State {
	return with(start, func(s *State) {
		s.MovedAt = at
		s.Tasks[0].At = 4
		s.Runs = putRun(s.Runs, run(4, Reviewer, cReviewer, 1))
		s.Owed = []Owed{{Effect: id, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
		s.LastEffect = id + 3
	})
}

// statesPassed is what a states pass of task a emits from effect id: the reviewer's task owed with
// the tester's report and no verdict, its open, the tester's phase-finished notice with no verdict,
// and the tester's run ended passed.
func statesPassed(id core.EffectID, carried Handoff) []Effect {
	owe := numbered(oweReviewer(), id)
	owe.Owe.Report = carried
	return []Effect{owe, openStep(id+1, reviewerSubject, int64(id)), finished(id+2, "a", 3, Tester, Testing, carried.Summary, ""),
		testerEnd(id+3, 1, ResultPassed, 0)}
}

// returnedTo is start once a states fail at at returned task a to place, the planner's (1) or the
// implementer's (2), from effect id.
func returnedTo(start State, at core.Time, place int64, id core.EffectID) State {
	role, claim := Implementer, cImplementer
	if place == 1 {
		role, claim = Planner, cPlanner
	}
	return with(start, func(s *State) {
		s.MovedAt = at
		s.Tasks[0].At, s.Tasks[0].Pass = place, 1
		back := run(place, role, claim, 2)
		back.MovedBack = true
		s.Runs = putRun(s.Runs, back)
		s.Rows = putRow(s.Rows, Row{Task: "a", Place: place, Role: role, Claim: claim})
		s.Owed = []Owed{{Effect: id, Claim: claim, Task: "a", Place: place, Role: role, Entry: 2}}
		s.LastEffect = id + 3
	})
}

// statesReturned is what a states fail of task a emits from effect id, returning it to place: its
// step's task owed moved back with the tester's report and the move's words, its open, the
// tester's phase-finished notice naming each failing check, and the tester's run ended failed.
func statesReturned(id core.EffectID, place int64, carried Handoff, why string, failing ...FailingCheck) []Effect {
	role, claim, phase := Implementer, cImplementer, Implementing
	if place == 1 {
		role, claim, phase = Planner, cPlanner, Planning
	}
	return []Effect{
		{ID: id, Kind: EffectOweTask, Owe: Owe{Claim: claim, Role: role, Task: "a", Place: place, Phase: phase, Entry: 2, MovedBack: true,
			Report: carried, Reason: why}},
		openStep(id+1, fmt.Sprintf("LEG-7/a/%d/%s/2", place, role), int64(id)),
		{ID: id + 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "a", Place: 3, Role: Tester, Phase: Testing,
			Summary: carried.Summary, Why: why, Head: "h2", Failing: failing}},
		testerEnd(id+3, 1, ResultFailed, place),
	}
}

// atHead is s with task a's own pull request, and the issue's, open at head, read at readAt (0 for
// no read at that head).
func atHead(s State, head string, readAt core.Time) State {
	return with(s, func(s *State) {
		s.PullRequest.Head = head
		s.Tasks[0].PullHead, s.Tasks[0].PullReadAt = head, readAt
	})
}

// twoWaiting is task a waiting on serial 3 at h2 beside task b, one testing step on the tester's
// second claim, waiting on serial 4 at h5, its own pull request o/r#8; the record holds every
// check yes at both heads.
func twoWaiting() State {
	start := statesTesting(statesHeld("a", "h2", true, []string{"unit"}, yes("unit")), statesHeld("b", "h5", true, []string{"unit"}, yes("unit")))
	return with(waitingOn(start, statesReport(3, nil), "h2", 2), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "b", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester2}}, At: 1, State: TaskRunning,
			PullState: PullRequestOpen, PullHead: "h5", PullRepo: "o/r", PullNumber: 8})
		s.Runs = append(s.Runs, Run{Task: "b", Place: 1, Role: Tester, Claim: cTester2, Entry: 2, Given: true})
		s.Rows = append(s.Rows, Row{Task: "b", Place: 1, Role: Tester, Claim: cTester2, Commit: "h5", Summary: "tests pass", Record: "rec-test-b",
			Version: 1, Report: testBody, Session: "s-tester-2", Completed: 210, Serial: 4, SerialKnown: true, TestedHead: "h5"})
	})
}

// bothMoved is twoWaiting once a testing event at 300 moved task a on to its reviewer and finished
// task b, and what it emitted.
func bothMoved() (State, []Effect) {
	state := with(movedOn(twoWaiting(), 300, 3), func(s *State) {
		s.Tasks[1].State = TaskDone
		s.LastEffect = 8
	})
	effects := append(statesPassed(3, statesHandoff("tests pass", testBody)),
		finished(7, "b", 1, Tester, Testing, "tests pass", ""),
		stepEnd(8, StepRecord{Task: "b", Place: 1, Role: Tester, Claim: cTester2, Entry: 2, Result: ResultPassed, Record: "rec-test-b", Commit: "h5"}))
	return state, effects
}

// statesC is attesting's report of task c whose test record carries serial 2, changed by change.
func statesC(change func(*Report)) Report {
	return cReport(func(r *Report) {
		r.Serial, r.SerialKnown = 2, true
		if change != nil {
			change(r)
		}
	})
}

// cWaiting is attesting with tested held, once r, a report of task c on a serial record, was taken
// at 200 and its effects reached last: no verdict on c's row, its evidence pending, and the heads
// its read proved joined.
func cWaiting(r Report, last core.EffectID, tested ...TestedStates) State {
	return with(attesting(), func(s *State) {
		s.Tested = tested
		s.Applied = []Applied{{Key: r.Key, Report: r.Body}}
		row := cRow(r, 200)
		row.Verdict, row.Serial, row.SerialKnown, row.TestedHead = "", 2, true, "c1"
		s.Rows = []Row{row}
		s.MovedAt = 200
		s.Evidence = []Attestation{evidenceOfC("a", "a1", ""), evidenceOfC("b", "b1", "")}
		s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
		s.LastEffect = last
	})
}

// cHandoff is task c's report as a move carries it from a row that holds no verdict.
func cHandoff(summary, body string) Handoff {
	return Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "c1", Summary: summary, Body: body}
}

// inputReturned is input's implementation step owed again from effect id on entry, moved back with
// c's report, for c's failure of it at head.
func inputReturned(id core.EffectID, input, claim, head string, entry int64, carried Handoff) []Effect {
	return []Effect{
		{ID: id, Kind: EffectOweTask, Owe: Owe{Claim: claim, Role: Implementer, Task: input, Place: 1, Phase: Implementing, Entry: entry, MovedBack: true,
			Report: carried, Failed: FailedInput{Task: "c", Place: 1, Input: input, Head: head}}},
		openStep(id+1, fmt.Sprintf("LEG-7/%s/1/implementer/%d", input, entry), int64(id)),
	}
}

func cEnd(id core.EffectID, result string) Effect {
	return stepEnd(id, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: result, Record: "rec-c", Commit: "c1"})
}

// testingSequences is every case of the testing move, by subject.
func testingSequences() []sequence {
	return slices.Concat(testingFenceSequences(), testingWaitSequences(), testingVerdictSequences(), testingHeadSequences(),
		testingEachTaskSequences(), testingBoundSequences(), testingStandingSequences(), testingAttesterSequences(),
		testingBoundRaceSequences(), testingOnMainSequences())
}

// The states, reports and words the cases of more than one subject share. Parallel cases can share
// them: with changes a clone, and Step changes no state it is given.
var (
	fenceUnmet       = statesHeld("a", "h2", false, nil)
	noSet            = statesHeld("a", "h2", true, nil)
	allYes           = statesHeld("a", "h2", true, []string{"lint", "unit"}, yes("lint"), yes("unit"))
	lintMissing      = statesHeld("a", "h2", true, []string{"lint", "unit"}, yes("unit"))
	unitFails        = statesHeld("a", "h2", true, []string{"unit"}, no("unit", "failed"))
	ciWaits          = statesHeld("a", "h2", true, []string{"ci", "unit"}, ciNotEnded("ci"), yes("unit"))
	unitFailed       = FailingCheck{Check: "unit", State: "no", Reason: "failed"}
	passHandoff      = statesHandoff("tests pass", testBody)
	r3               = statesReport(3, nil)
	setWaits         = pending(waitingOn(statesTesting(noSet), r3, "h2", 2), waitOf(3))
	lintWaits        = pending(waitingOn(statesTesting(lintMissing), r3, "h2", 2), waitOf(3))
	movedAway        = atHead(statesTesting(ciWaits), "h3", 0)
	movedTaken       = pending(waitingOn(movedAway, r3, "h2", 3), waitOf(3))
	ciMovedFailed    = FailingCheck{Check: "ci", State: "unknown", Reason: reasonNoResult, MovedTo: "h3"}
	unitFailReturned = returnedTo(waitingOn(statesTesting(unitFails), r3, "h2", 0), 200, 2, 1)
)

const (
	fenceUnmetWords = "the move holds the task in testing: test record rec-test names check states serial 3, and at its bound the daemon still holds " +
		"no state event of the issue through it, so nothing has decided the tester's step at h2; an event that reaches serial 3 decides it then"
	setWords   = "the move waits for Dispatch's states at h2"
	lintWords  = "the move waits for the states of lint (state missing) at h2"
	headWords  = "the move waits for a read of the pull request after the tester's report: the tester tested h2, the record holds h3, and ci have not ended at h2"
	movedWords = "these checks do not pass at h2: ci: unknown (no_result; the pull request moved to h3)"
)

// stateEvent is the testing event at at of a check state Dispatch published.
func stateEvent(at core.Time) Event { return NewTesting(at, CauseState, TestingWait{}) }

// boundEvent is the testing event at at of w's bound.
func boundEvent(at core.Time, w TestingWait) Event { return NewTesting(at, CauseWaitBound, w) }

// bringing is the change of the record to holding tested before an event: the states a state
// event brings.
func bringing(tested ...TestedStates) func(*State) { return func(s *State) { s.Tested = tested } }

// testingFenceSequences is the testing move's cases of the fence: a report waits until the record
// holds every state event of the issue through its serial.
func testingFenceSequences() []sequence {
	fenceWords := func(serial int64) string {
		return fmt.Sprintf("the move waits for Dispatch's check states through serial %d at h2", serial)
	}
	failNamed := statesReport(3, func(r *Report) { r.Verdict, r.Summary, r.Body, r.ReturnTo = VerdictFail, "tests fail", failBody, 1 })
	fenceTaken := pending(waitingOn(statesTesting(fenceUnmet), failNamed, "h2", 2), waitOf(3))
	r0 := statesReport(0, nil)
	return []sequence{
		{
			name: "a tester's report on a serial record is taken with no verdict, keeping its serial, its named return and the tested head, " +
				"and waits for the fence, asking its bound; the bound tells the owner once that the fence is unmet, and a state event tells nothing",
			control: "the report writes its verdict on the row, or keeps no serial, return or tested head; or a wait asks no bound; " +
				"or the bound tells nothing, or tells again; or a state event tells the owner again",
			start: statesTesting(fenceUnmet),
			steps: []step{
				{NewReport(200, failNamed), fenceTaken, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests fail", "h2", WaitsForFence, fenceWords(3))}},
				{boundEvent(300, waitOf(3)), boundTold(fenceTaken, 3), []Effect{waitTold(3, "tests fail", "h2", WaitsForFenceUnmet, fenceUnmetWords)}},
				{boundEvent(350, waitOf(3)), boundTold(fenceTaken, 3), nil},
				{stateEvent(400), boundTold(fenceTaken, 3), nil},
			},
		},
		{
			name:    "a report of serial 0 below the fence waits, asks its bound and tells the owner",
			control: "the bound is asked only from serial 1",
			start:   statesTesting(fenceUnmet),
			steps: []step{{NewReport(200, r0), pending(waitingOn(statesTesting(fenceUnmet), r0, "h2", 2), waitOf(0)),
				[]Effect{waitBound(1, waitOf(0)), waitTold(2, "tests pass", "h2", WaitsForFence, fenceWords(0))}}},
		},
	}
}

// testingWaitSequences is the testing move's cases of a wait on the states held at the tested head:
// for its set of checks, for a check with no state, and for a CI check whose job has not ended.
func testingWaitSequences() []sequence {
	ciTwoWaits := statesHeld("a", "h2", true, []string{"ci", "ci-2", "unit"}, ciNotEnded("ci"),
		CheckState{Check: "ci-2", State: "unknown", Reason: reasonReadFailed, CICase: "unit"}, yes("unit"))
	ciWaitsTaken := pending(waitingOn(statesTesting(ciWaits), r3, "h2", 2), waitOf(3))
	const ciWords = "the move waits for the states of ci (CI job not ended) at h2"
	return []sequence{
		{
			name: "a head with no set of checks held waits for the set and asks its bound; a state event tells nothing more, " +
				"and the bound tells the wait again in the bound's words",
			control: "a head with no set held is judged as an empty set, which passes; or a wait for the set asks no bound; " +
				"or its bound tells nothing",
			start: statesTesting(noSet),
			steps: []step{
				{NewReport(200, r3), setWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForSet, setWords)}},
				{stateEvent(300), setWaits, nil},
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
			},
		},
		{
			name: "a CI check whose job has not ended and whose state names no result waits at the current head, read failed too, " +
				"and no read is asked of a pull request at the tested head",
			control: "a not-ended CI check fails at the current head; or a read is asked while the pull request stands at the tested head",
			start:   statesTesting(ciTwoWaits),
			steps: []step{{NewReport(200, r3), pending(waitingOn(statesTesting(ciTwoWaits), r3, "h2", 2), waitOf(3)),
				[]Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks,
					"the move waits for the states of ci (CI job not ended), ci-2 (CI job not ended) at h2", "ci", "ci-2")}}},
		},
		{
			name: "a check with no state waits, whatever the others read; the end of a read tells nothing of that wait, " +
				"and its bound tells it again in the bound's words",
			control: "a check with no state is judged as failing or as passing; or the end of a read tells of a wait for checks; " +
				"or the bound of a wait for checks tells nothing",
			start: statesTesting(lintMissing),
			steps: []step{
				{NewReport(200, r3), lintWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks, lintWords, "lint")}},
				{NewTesting(300, CauseHeadUnread, waitOf(3)), lintWaits, nil},
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
			},
		},
		{
			name:    "the bound of a wait for a CI check whose job has not ended names the check and that its CI job has not ended",
			control: "the notice names a CI check whose job has not ended as one whose state is missing; or the bound of a wait for checks tells nothing",
			start:   statesTesting(ciWaits),
			steps: []step{
				{NewReport(200, r3), ciWaitsTaken, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks, ciWords, "ci")}},
				{boundEvent(310, waitOf(3)), boundTold(ciWaitsTaken, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+ciWords, "ci")}},
			},
		},
	}
}

// testingVerdictSequences is the testing move's cases of a decision on conclusive states: every
// judged check yes moves the task on, and a check that does not pass sends the work back, naming the
// check, to the step the report named where the walk takes it, else by the walk's default.
func testingVerdictSequences() []sequence {
	passNamed := statesReport(3, func(r *Report) { r.ReturnTo = 1 })
	leavesCI := func(on bool) State {
		return with(statesTesting(statesHeld("a", "h2", true, []string{"build", "unit"},
			CheckState{Check: "build", State: "no", Reason: "failed", CICase: "unit"}, yes("unit"))), func(s *State) { s.LeavesCI = on })
	}
	buildFailed := FailingCheck{Check: "build", State: "no", Reason: "failed"}
	const buildWords = "these checks do not pass at h2: build: no (failed)"
	ciEnded := statesHeld("a", "h2", true, []string{"ci"}, CheckState{Check: "ci", State: "unknown", Reason: reasonNoResult, CICase: "unit", Ended: true})
	ciEndedFailed := FailingCheck{Check: "ci", State: "unknown", Reason: reasonNoResult}
	const ciEndedWords = "these checks do not pass at h2: ci: unknown (no_result)"
	pastLine := with(waitingOn(statesTesting(unitFails), r3, "h2", 2), func(s *State) { s.Rows[2].ReturnTo = 9 })
	childOpen := with(statesTesting(unitFails), openChildren(OpenChild{Key: "LEG-8", Status: "todo"}))
	return []sequence{
		{
			name:    "every check yes moves the task on, leaving the step the report named for a return unused, with no verdict on the row or the move",
			control: "a pass of every check returns the work to the step the report named; or the move carries or tells a verdict",
			start:   statesTesting(allYes),
			steps: []step{{NewReport(200, passNamed), movedOn(waitingOn(statesTesting(allYes), passNamed, "h2", 0), 200, 1),
				statesPassed(1, passHandoff)}},
		},
		{
			name:    "with LeavesCI a check whose state names a CI case is not judged",
			control: "LeavesCI is read as off, so the CI check's no fails the step",
			start:   leavesCI(true),
			steps:   []step{{NewReport(200, r3), movedOn(waitingOn(leavesCI(true), r3, "h2", 0), 200, 1), statesPassed(1, passHandoff)}},
		},
		{
			name:    "with LeavesCI off a CI check is judged, and its no returns the work by the walk's default, naming it",
			control: "a check whose state names a CI case is skipped whatever LeavesCI says",
			start:   leavesCI(false),
			steps: []step{{NewReport(200, r3), returnedTo(waitingOn(leavesCI(false), r3, "h2", 0), 200, 2, 1),
				statesReturned(1, 2, passHandoff, buildWords, buildFailed)}},
		},
		{
			name:    "a CI check whose job ended with no result fails",
			control: "a CI check with no result waits once its job ended",
			start:   statesTesting(ciEnded),
			steps: []step{{NewReport(200, r3), returnedTo(waitingOn(statesTesting(ciEnded), r3, "h2", 0), 200, 2, 1),
				statesReturned(1, 2, passHandoff, ciEndedWords, ciEndedFailed)}},
		},
		{
			name: "a states fail that returns the work while an open Dispatch child holds the start names the failing checks as the wait's " +
				"cause, on the held start, the wait's reason and the awaiting-children notice",
			control: "the held start carries no reason; or the wait and its notice name the tester's completion, as a verdict's would",
			start:   childOpen,
			steps: []step{{NewReport(200, r3), with(waitingOn(childOpen, r3, "h2", 3), func(s *State) {
				s.Tasks[0].At, s.Tasks[0].Pass, s.Tasks[0].State = 2, 1, TaskAwaitingChildren
				waited(s, Implementing, failedWords+", while these Dispatch children of LEG-7 were open: LEG-8 (todo)", 200, "LEG-8")
			}), []Effect{
				{ID: 1, Kind: EffectAwaitChildren, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
					MovedBack: true, Report: passHandoff, Reason: failedWords}, Notice: Notice{Why: failedWords}},
				{ID: 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeAwaitingChildren, Task: "a", Place: 2, Role: Architect,
					Phase: Testing, Summary: "tests pass", Why: awaitingWords("implementing", failedWords, "LEG-8 (todo)", "", "")}},
				testerEnd(3, 1, ResultFailed, 2),
			}}},
		},
		{
			name:    "a failing check returns the work to the step the report named where the walk takes it, naming the check",
			control: "namedReturn ignores the step the report named",
			start:   statesTesting(unitFails),
			steps: []step{{NewReport(200, passNamed), returnedTo(waitingOn(statesTesting(unitFails), passNamed, "h2", 0), 200, 1, 1),
				statesReturned(1, 1, passHandoff, failedWords, unitFailed)}},
		},
		{
			name:    "a failing check whose named step the walk no longer takes returns the work by the walk's default",
			control: "namedReturn takes the named step whether or not the walk takes it",
			start:   pastLine,
			steps:   []step{{stateEvent(300), returnedTo(pastLine, 300, 2, 3), statesReturned(3, 2, passHandoff, failedWords, unitFailed)}},
		},
	}
}

// testingHeadSequences is the testing move's cases of the head the states are read at, the commit
// the report named, else the head of the task's own pull request when the report was taken, and of a
// pull request that stands at another head.
func testingHeadSequences() []sequence {
	const (
		headUnread = "the move could not read the pull request after the tester's report, so it holds the task: the tester tested h2, " +
			"the record holds h3, and ci have not ended at h2"
		testedHeadWords = "the move holds the task in testing: the tester's report on test record rec-test named no commit, and the task's own pull " +
			"request named no head when it was taken, so no head holds the check states that decide the step, and nothing moves the task"
	)
	movedLintMissing := atHead(statesTesting(statesHeld("a", "h2", true, []string{"ci", "lint", "unit"}, ciNotEnded("ci"), yes("unit"))), "h3", 0)
	readAfter := waitingOn(atHead(statesTesting(ciWaits), "h3", 250), r3, "h2", 3)
	readBefore := waitingOn(atHead(statesTesting(ciWaits), "h3", 150), r3, "h2", 3)
	noCommit := statesReport(3, func(r *Report) { r.Commit = "" })
	noPull := with(statesTesting(allYes), func(s *State) {
		s.Tasks[0].PullState, s.Tasks[0].PullHead = "", ""
	})
	noHeadWaits := with(waitingOn(noPull, noCommit, "", 1), func(s *State) {
		s.Told = []Told{{Kind: ToldTestingBound, Key: "LEG-7:3:a:200"}}
	})
	headNamedLater := waitingOn(statesTesting(allYes), noCommit, "", 1)
	passesAtH3 := atHead(statesTesting(unitFails, statesHeld("a", "h3", true, []string{"unit"}, yes("unit"))), "h3", 0)
	return []sequence{
		{
			name: "a pull request at another head that no read answered after the report owes a read and waits for the head; the read's end " +
				"tells once, a stale end and a state event tell nothing, a head move asks the read again, and the bound tells in its words",
			control: "the move asks no read of a pull request at another head; or it waits for the checks, not the head; or the read's end tells " +
				"nothing, or acts on a report that no longer stands; or a state event tells; or a head move asks no read; or the bound tells nothing",
			start: movedAway,
			steps: []step{
				{NewReport(200, r3), movedTaken, []Effect{readTested(1, waitOf(3)), waitBound(2, waitOf(3)),
					waitTold(3, "tests pass", "h2", WaitsForHead, headWords, "ci")}},
				{NewTesting(300, CauseHeadUnread, waitOf(3)), lastAt(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHeadUnread, headUnread, "ci")}},
				{NewTesting(310, CauseHeadUnread, func() TestingWait { w := waitOf(3); w.Completed = 150; return w }()), lastAt(movedTaken, 4), nil},
				{stateEvent(320), lastAt(movedTaken, 4), nil},
				{NewTesting(330, CauseHeadMove, TestingWait{}), lastAt(movedTaken, 5), []Effect{readTested(5, waitOf(3))}},
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 6), []Effect{waitTold(6, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
			},
		},
		{
			name:    "a pull request at another head waits for the checks, not the head, while a check such a read would not fail waits too",
			control: "the move waits for the head while a check with no state waits beside the CI check",
			start:   movedLintMissing,
			steps: []step{
				{NewReport(200, r3), pending(waitingOn(movedLintMissing, r3, "h2", 3), waitOf(3)), []Effect{readTested(1, waitOf(3)), waitBound(2, waitOf(3)),
					waitTold(3, "tests pass", "h2", WaitsForChecks, "the move waits for the states of ci (CI job not ended), lint (state missing) at h2", "ci", "lint")}},
				{NewTesting(300, CauseHeadUnread, waitOf(3)), pending(waitingOn(movedLintMissing, r3, "h2", 3), waitOf(3)), nil},
			},
		},
		{
			name: "once a read answered after the report shows the pull request at another head, the not-ended CI check fails, " +
				"naming the head it moved to",
			control: "formerHead never counts a read answered after the report, so the CI check waits on",
			start:   readAfter,
			steps: []step{{NewTesting(300, CauseHeadRead, TestingWait{}), returnedTo(readAfter, 300, 2, 4),
				statesReturned(4, 2, passHandoff, movedWords, ciMovedFailed)}},
		},
		{
			name:    "a read answered before the report proves nothing: the move still waits for the head and a read tells nothing",
			control: "formerHead counts a read answered before the report, so the CI check fails",
			start:   readBefore,
			steps:   []step{{NewTesting(300, CauseHeadRead, TestingWait{}), readBefore, nil}},
		},
		{
			name:    "a report that names no commit reads the states at the head of the task's own open pull request",
			control: "TestedHeadOf reads only the report's commit, so the move holds the task for a head",
			start:   statesTesting(allYes),
			steps: []step{{NewReport(200, noCommit), movedOn(waitingOn(statesTesting(allYes), noCommit, "h2", 0), 200, 1),
				func() []Effect {
					carried := passHandoff
					carried.Head = ""
					effects := statesPassed(1, carried)
					effects[3].Step.Commit = ""
					return effects
				}()}},
		},
		{
			name: "a report that names no commit while the task's own pull request names no head tells the owner at once, asks no bound, " +
				"and holds the task",
			control: "the report with no tested head asks a bound; or the owner is told of it at every decision",
			start:   noPull,
			steps: []step{
				{NewReport(200, noCommit), noHeadWaits, []Effect{waitTold(1, "tests pass", "", WaitsForTestedHead, testedHeadWords)}},
				{stateEvent(300), noHeadWaits, nil},
				{NewTesting(310, CauseHeadMove, TestingWait{}), noHeadWaits, nil},
				{boundEvent(320, TestingWait{Task: "a", Entry: 1, Completed: 200, Record: "rec-test", Serial: 3}), noHeadWaits, nil},
			},
		},
		{
			name:    "a report taken with no tested head stays held when the task's own pull request later names one",
			control: "the move reads the pull request's head again after the report was taken",
			start:   headNamedLater,
			steps:   []step{{NewTesting(300, CauseHeadMove, TestingWait{}), headNamedLater, nil}},
		},
		{
			name:    "a report that names its commit is decided on that commit's states while the task's own pull request stands at another head",
			control: "TestedHeadOf takes the open pull request's head before the report's commit, so the states at h3 pass the step",
			start:   passesAtH3,
			steps: []step{{NewReport(200, r3), returnedTo(waitingOn(passesAtH3, r3, "h2", 1), 200, 2, 2),
				append([]Effect{readTested(1, waitOf(3))}, statesReturned(2, 2, passHandoff, failedWords, unitFailed)...)}},
		},
	}
}

// testingEachTaskSequences is the testing move's cases of one testing event that decides each
// waiting task.
func testingEachTaskSequences() []sequence {
	return []sequence{
		{
			name:    "a state event decides each waiting task, in task order",
			control: "the testing event decides only the first waiting task, or none for a state event",
			start:   twoWaiting(),
			steps:   []step{func() step { s, e := bothMoved(); return step{stateEvent(300), s, e} }()},
		},
		{
			name:    "a read of a pull request decides each waiting task",
			control: "the testing event ignores a read",
			start:   twoWaiting(),
			steps:   []step{func() step { s, e := bothMoved(); return step{NewTesting(300, CauseHeadRead, TestingWait{}), s, e} }()},
		},
		{
			name:    "a head move decides each waiting task",
			control: "the testing event ignores a head move",
			start:   twoWaiting(),
			steps:   []step{func() step { s, e := bothMoved(); return step{NewTesting(300, CauseHeadMove, TestingWait{}), s, e} }()},
		},
	}
}

// testingBoundSequences is the testing move's cases of a wait's bound: the report it acts on, what it
// tells, and the decision it makes on the states held then.
func testingBoundSequences() []sequence {
	fenceWaits := pending(waitingOn(statesTesting(fenceUnmet), r3, "h2", 2), waitOf(3))
	staleWait := TestingWait{Task: "a", Entry: 1, Completed: 150, Record: "rec-old", Serial: 2, Tested: "h1", Repo: "o/r", Number: 7}
	return []sequence{
		{
			name:    "a wait's bound decides the move again on the states held then",
			control: "the bound only tells, so states that arrived without an event of their own never decide",
			start:   with(fenceWaits, func(s *State) { s.Tested = []TestedStates{allYes} }),
			steps: []step{{boundEvent(300, waitOf(3)), movedOn(fired(with(fenceWaits, func(s *State) { s.Tested = []TestedStates{allYes} })), 300, 3),
				statesPassed(3, passHandoff)}},
		},
		{
			name:    "a wait's bound and a read's end act only on the report their wait names, and the end of a read tells nothing of a wait for the fence",
			control: "a bound or a read's end acts on a wait of another task, completion, record or serial; or the end of a read tells of a fence wait",
			start:   fenceWaits,
			steps: func() []step {
				var steps []step
				for _, change := range []func(*TestingWait){
					func(w *TestingWait) { w.Task = "b" },
					func(w *TestingWait) { w.Completed = 150 },
					func(w *TestingWait) { w.Record = "rec-other" },
					func(w *TestingWait) { w.Serial = 2 },
				} {
					w := waitOf(3)
					change(&w)
					steps = append(steps, step{boundEvent(300, w), fenceWaits, nil})
				}
				told := boundTold(fenceWaits, 3)
				return append(steps,
					step{boundEvent(310, waitOf(3)), told, []Effect{waitTold(3, "tests pass", "h2", WaitsForFenceUnmet, fenceUnmetWords)}},
					step{NewTesting(320, CauseHeadUnread, waitOf(3)), told, nil})
			}(),
		},
		{
			name: "a later run of the tester's step leaves the report that waits as it is: its bound, asked on the run before, " +
				"still names it and tells once",
			control: "the report's identity reads the run's entry, so the agent's next hand-off at the step leaves the waiting " +
				"report with no bound that names it and nothing tells",
			start: laterRun(fenceWaits),
			steps: []step{{boundEvent(310, waitOf(3)), boundTold(laterRun(fenceWaits), 3),
				[]Effect{waitTold(3, "tests pass", "h2", WaitsForFenceUnmet, fenceUnmetWords)}}},
		},
		{
			name: "a bound that arrives for a report that no longer stands drops its own pending entry, tells nothing, and keeps the " +
				"pending bound of the report that stands, which then tells once",
			control: "a bound drops a pending entry only where it names the report that stands, leaving a stale entry; or it drops " +
				"every pending entry, losing the later report's bound; or a stale bound tells",
			start: with(fenceWaits, func(s *State) { s.WaitBounds = []TestingWait{staleWait, waitOf(3)} }),
			steps: []step{
				{boundEvent(300, staleWait), fenceWaits, nil},
				{boundEvent(310, waitOf(3)), boundTold(fenceWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForFenceUnmet, fenceUnmetWords)}},
			},
		},
		{
			name:    "a stale wait's bound or read's end leaves a task whose states would move it where it stands",
			control: "a bound or a read's end decides a task whose wait it does not name",
			start:   with(fenceWaits, func(s *State) { s.Tested = []TestedStates{allYes} }),
			steps: []step{
				{boundEvent(300, func() TestingWait { w := waitOf(3); w.Record = "rec-other"; return w }()), with(fenceWaits, func(s *State) { s.Tested = []TestedStates{allYes} }), nil},
				{NewTesting(310, CauseHeadUnread, func() TestingWait { w := waitOf(3); w.Serial = 4; return w }()),
					with(fenceWaits, func(s *State) { s.Tested = []TestedStates{allYes} }), nil},
			},
		},
	}
}

// testingStandingSequences is the testing move's cases of the report that stands (StandingTester): one
// whose task waits on its join, its agent or a verifying, and one whose task a decision already moved
// on, sent back or held at the merge's gate.
func testingStandingSequences() []sequence {
	joinWaits := with(waitingOn(statesTesting(allYes), r3, "h2", 2), func(s *State) { s.Tasks[0].Wait = WaitJoin })
	agentWaits := with(waitingOn(statesTesting(allYes), r3, "h2", 2), func(s *State) { s.Tasks[0].Wait = WaitAgent })
	verifyingWaits := pending(with(waitingOn(statesTesting(allYes), r3, "h2", 2), func(s *State) { s.Tasks[0].Wait = WaitVerifying }), waitOf(3))
	waitsOnNothing := pending(waitingOn(statesTesting(allYes), r3, "h2", 2), waitOf(3))
	gateStart := with(mergingTask(), func(s *State) { s.Tested = []TestedStates{statesHeld("m", "m1", true, []string{"unit"}, yes("unit"))} })
	gateReport := mReport(true)
	gateReport.Key, gateReport.Serial, gateReport.SerialKnown = "m-states", 2, true
	gateHeld := with(mTaken(gateStart, gateReport), func(s *State) {
		s.Rows[0].Verdict, s.Rows[0].Serial, s.Rows[0].SerialKnown, s.Rows[0].TestedHead = "", 2, true, "m1"
		s.Tasks[0].Wait, s.Tasks[0].JoinedInputs = WaitAttestation, nil
		s.LastEffect = 2
	})
	gateWait := TestingWait{Task: "m", Entry: 1, Completed: 200, Record: "rec-m", Serial: 2, Tested: "m1"}
	moved := movedOn(waitingOn(statesTesting(allYes), r3, "h2", 0), 200, 1)
	return []sequence{
		{
			name: "a tester's report of a task that waits on its join is not decided, whatever the states read, and its bound tells " +
				"the owner once what the task waits for",
			control: "testingEvent and decideTesting both take a report whose task waits on its join; or the bound of a report whose task " +
				"waits tells nothing, or tells again",
			start: joinWaits,
			steps: []step{{stateEvent(300), joinWaits, nil},
				{boundEvent(310, waitOf(3)), boundTold(joinWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForTaskWait,
					"at the bound of its wait the move still holds the task in testing, and nothing moves it until the wait ends: "+
						"the task waits for join, and the check states at h2 decide the tester's report once it no longer does")}},
				{boundEvent(320, waitOf(3)), boundTold(joinWaits, 3), nil}},
		},
		{
			name:    "a tester's report of a task that waits on its agent is not decided, whatever the states read",
			control: "testingEvent and decideTesting both take a report whose task waits on its agent",
			start:   agentWaits,
			steps:   []step{{stateEvent(300), agentWaits, nil}, {NewTesting(310, CauseHeadMove, TestingWait{}), agentWaits, nil}},
		},
		{
			name: "a tester's report of a task that waits on a verifying is no standing report: no state event or head move decides it, " +
				"and its bound tells nothing and only stops being pending",
			control: "StandingTester takes a task that waits on a verifying, so its bound tells the owner what the task waits for",
			start:   verifyingWaits,
			steps: []step{
				{stateEvent(300), verifyingWaits, nil},
				{NewTesting(310, CauseHeadMove, TestingWait{}), verifyingWaits, nil},
				{boundEvent(320, waitOf(3)), fired(verifyingWaits), nil},
				{stateEvent(330), fired(verifyingWaits), nil},
			},
		},
		{
			name:    "the same report stands again once its task waits on nothing, and the states held decide it",
			control: "StandingTester refuses a report whose task waits on nothing, as it refuses one that waits on a verifying",
			start:   waitsOnNothing,
			steps:   []step{{stateEvent(300), movedOn(waitsOnNothing, 300, 3), statesPassed(3, passHandoff)}},
		},
		{
			name:    "a testing event after a states fail returned the task changes nothing",
			control: "StandingTester reads the tester's row of a task that no longer stands at testing",
			start:   unitFailReturned,
			steps:   []step{{stateEvent(300), unitFailReturned, nil}},
		},
		{
			name:    "a testing event after a states pass moved the task on changes nothing",
			control: "StandingTester reads the tester's row of a task that moved past testing",
			start:   moved,
			steps:   []step{{stateEvent(300), moved, nil}, {NewTesting(310, CauseHeadMove, TestingWait{}), moved, nil}},
		},
		{
			name: "a states pass the merge's gate holds is decided once: later testing events and head moves change nothing, " +
				"with no move time and no read asked again",
			control: "StandingTester takes a task its decision held at the merge's gate, so its bound tells the owner of a report already decided; or a " +
				"testing event settles the attestations where no decision moved a task",
			start: gateStart,
			steps: []step{
				{NewReport(200, gateReport), gateHeld, []Effect{{ID: 1, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "m", Position: 2, Entry: 1}},
					stepEnd(2, StepRecord{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed, Record: "rec-m", Commit: "m1"})}},
				{stateEvent(300), gateHeld, nil},
				{NewTesting(310, CauseHeadMove, TestingWait{}), gateHeld, nil},
				{NewTesting(320, CauseHeadRead, TestingWait{}), gateHeld, nil},
				{boundEvent(330, gateWait), gateHeld, nil},
			},
		},
	}
}

// testingAttesterSequences is the testing move's cases of an attester's report, whose evidence of its
// inputs waits for the decision on the states.
func testingAttesterSequences() []sequence {
	cFenceStart := with(attesting(), func(s *State) { s.Tested = []TestedStates{statesHeld("c", "c1", false, nil)} })
	cPass := statesC(nil)
	cFenceWait := TestingWait{Task: "c", Entry: 1, Completed: 200, Record: "rec-c", Serial: 2, Tested: "c1"}
	cAllYes := statesHeld("c", "c1", true, []string{"unit"}, yes("unit"))
	cUnitFails := statesHeld("c", "c1", true, []string{"unit"}, no("unit", "failed"))
	cFailA := statesC(func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} })
	cPassed := with(cWaiting(cPass, 2, cAllYes), func(s *State) {
		s.MovedAt = 300
		s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictPass), evidenceOfC("b", "b1", VerdictPass)}
		s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
		s.Tasks[2].State, s.Tasks[2].PassedHead = TaskPassed, "c1"
		s.LastEffect = 5
	})
	cFailedA := with(cWaiting(cFailA, 3, cUnitFails), func(s *State) {
		s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictFail), evidenceOfC("b", "b1", VerdictPass)}
		s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
		s.Tasks[2].Wait = WaitAttestation
		s.Runs = []Run{s.Runs[0], {Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, MovedBack: true, Given: true}, s.Runs[1], s.Runs[2]}
		s.Owed = []Owed{{Effect: 1, Claim: cImplA, Task: "a", Place: 1, Role: Implementer, Entry: 3}}
	})
	cFailWait := TestingWait{Task: "c", Entry: 1, Completed: 200, Record: "rec-c", Serial: 2, Tested: "c1"}
	return []sequence{
		{
			name:    "an attester's report on a serial record keeps its evidence pending while the move waits",
			control: "the evidence of a report on a serial record is kept with the report's verdict",
			start:   cFenceStart,
			steps: []step{{NewReport(200, cPass), pending(cWaiting(cPass, 2, statesHeld("c", "c1", false, nil)), cFenceWait), []Effect{waitBound(1, cFenceWait),
				{ID: 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "c", Place: 1, Role: Tester, Phase: Testing,
					Summary: "tests pass", Why: "the move waits for Dispatch's check states through serial 2 at c1", Head: "c1", WaitsFor: WaitsForFence}}}}},
		},
		{
			name:    "every check yes settles the attester's pending evidence as passes",
			control: "settleTesterEvidence leaves the evidence pending, so no input completes",
			start:   cWaiting(cPass, 2, cAllYes),
			steps: []step{{stateEvent(300), cPassed, []Effect{
				{ID: 3, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "c", Place: 1, Role: Tester, Phase: Testing,
					Summary: "tests pass"}},
				cEnd(4, ResultPassed),
				{ID: 5, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Attempt: 1, Position: 1, Entry: 1}}}}},
		},
		{
			name:    "a testing event after an attester's states pass changes nothing",
			control: "StandingTester takes a task that passed at its testing place",
			start:   cPassed,
			steps:   []step{{stateEvent(400), cPassed, nil}},
		},
		{
			name:    "a failing check fails the inputs the attester's report named, and the others pass",
			control: "settleTesterEvidence fails every input whatever the report named",
			start:   with(attesting(), func(s *State) { s.Tested = []TestedStates{cUnitFails} }),
			steps: []step{
				{NewReport(200, cFailA), cFailedA, append(inputReturned(1, "a", cImplA, "a1", 3, cHandoff("tests fail", failBody)), cEnd(3, ResultFailed))},
			},
		},
		{
			name:    "an attester's states fail that returned its inputs is decided once: later testing events change nothing",
			control: "StandingTester takes an attester its decision left waiting for attestation, so its bound tells the owner of a report already decided",
			start:   cFailedA,
			steps: []step{
				{stateEvent(300), cFailedA, nil},
				{NewTesting(310, CauseHeadMove, TestingWait{}), cFailedA, nil},
				{boundEvent(320, cFailWait), cFailedA, nil},
			},
		},
		{
			name:    "a failing check fails every input where the attester's report named none",
			control: "settleTesterEvidence fails no input where the report named none",
			start:   with(attesting(), func(s *State) { s.Tested = []TestedStates{cUnitFails} }),
			steps: []step{{NewReport(200, cPass), with(cWaiting(cPass, 5, cUnitFails), func(s *State) {
				s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictFail), evidenceOfC("b", "b1", VerdictFail)}
				s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
				s.Tasks[1].State, s.Tasks[1].Pass = TaskRunning, 1
				s.Tasks[2].Wait = WaitAttestation
				s.Runs = []Run{s.Runs[0], {Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, MovedBack: true, Given: true},
					s.Runs[1], {Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 4, MovedBack: true, Given: true}, s.Runs[2]}
				s.Owed = []Owed{{Effect: 1, Claim: cImplA, Task: "a", Place: 1, Role: Implementer, Entry: 3},
					{Effect: 3, Claim: cImplB, Task: "b", Place: 1, Role: Implementer, Entry: 4}}
			}), append(append(inputReturned(1, "a", cImplA, "a1", 3, cHandoff("tests pass", testBody)),
				inputReturned(3, "b", cImplB, "b1", 4, cHandoff("tests pass", testBody))...), cEnd(5, ResultFailed))}},
		},
	}
}

// testingBoundRaceSequences is the testing move's cases of an event that brings what a wait waits for
// before or after its bound told the wait, and of a second bound of the same wait.
func testingBoundRaceSequences() []sequence {
	lintFails := statesHeld("a", "h2", true, []string{"lint", "unit"}, no("lint", "failed"), yes("unit"))
	lintFailed := FailingCheck{Check: "lint", State: "no", Reason: "failed"}
	const lintFailedWords = "these checks do not pass at h2: lint: no (failed)"
	// readAt is the change a read of task a's own pull request brings, answered at at, after the
	// report, at the head the record holds, with the record then holding tested where any is given:
	// a read brings no state, so it decides on the states the record holds when it comes.
	readAt := func(at core.Time, tested ...TestedStates) func(*State) {
		return func(s *State) {
			s.Tasks[0].PullReadAt = at
			if tested != nil {
				s.Tested = tested
			}
		}
	}
	// pushed is the change before a head move: a push of task a's own pull request to h4, which
	// clears the read of its head, with the record then holding tested. The push alone decides
	// nothing, since no read proves the pull request left h2: the head move decides on the states
	// the record holds when it comes.
	pushed := func(tested ...TestedStates) func(*State) {
		return func(s *State) {
			s.PullRequest.Head = "h4"
			s.Tasks[0].PullHead, s.Tasks[0].PullReadAt = "h4", 0
			s.Tested = tested
		}
	}
	// ciEndedAs is what the record holds at h2 once ci's CI job ended there, ci reading state for
	// reason.
	ciEndedAs := func(state, reason string) TestedStates {
		return statesHeld("a", "h2", true, []string{"ci", "unit"}, CheckState{Check: "ci", State: state, Reason: reason, CICase: "unit", Ended: true},
			yes("unit"))
	}
	headMove := func(at core.Time) Event { return NewTesting(at, CauseHeadMove, TestingWait{}) }
	headRead := func(at core.Time) Event { return NewTesting(at, CauseHeadRead, TestingWait{}) }
	ciFailed := FailingCheck{Check: "ci", State: "no", Reason: "failed"}
	const ciFailedWords = "these checks do not pass at h2: ci: no (failed)"
	setReport := step{NewReport(200, r3), setWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForSet, setWords)}}
	lintReport := step{NewReport(200, r3), lintWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks, lintWords, "lint")}}
	headReport := step{NewReport(200, r3), movedTaken, []Effect{readTested(1, waitOf(3)), waitBound(2, waitOf(3)),
		waitTold(3, "tests pass", "h2", WaitsForHead, headWords, "ci")}}
	return []sequence{
		{
			name:    "a second bound of a wait for the set tells nothing",
			control: "tellTestingBoundOnce tells at every bound of the same report",
			start:   statesTesting(noSet),
			steps: []step{
				{NewReport(200, r3), setWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForSet, setWords)}},
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{boundEvent(320, waitOf(3)), boundTold(setWaits, 3), nil},
			},
		},
		{
			name:    "a state event that brings the set before the bound decides the wait for the set, and the bound then tells nothing",
			control: "a state event decides no report that waits for the set, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{stateEvent(300), movedOn(with(setWaits, bringing(allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(setWaits, bringing(allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: bringing(allYes)},
		},
		{
			name:    "a state event that brings the set after the bound told the wait for the set still decides",
			control: "a report whose bound told is decided no more",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{stateEvent(400), movedOn(with(boundTold(setWaits, 3), bringing(allYes)), 400, 4), statesPassed(4, passHandoff)},
			},
			changes: map[int]func(*State){2: bringing(allYes)},
		},
		{
			name:    "a second bound of a wait for a check's state tells nothing",
			control: "tellTestingBoundOnce tells at every bound of the same report",
			start:   statesTesting(lintMissing),
			steps: []step{
				{NewReport(200, r3), lintWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks, lintWords, "lint")}},
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{boundEvent(320, waitOf(3)), boundTold(lintWaits, 3), nil},
			},
		},
		{
			name:    "a state event that brings the check's state before the bound decides the wait for it, and the bound then tells nothing",
			control: "a state event decides no report that waits for a check, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{stateEvent(300), movedOn(with(lintWaits, bringing(allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(lintWaits, bringing(allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: bringing(allYes)},
		},
		{
			name:    "a state event that brings the check's state after the bound told the wait for it still decides",
			control: "a report whose bound told is decided no more",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{stateEvent(400), returnedTo(with(boundTold(lintWaits, 3), bringing(lintFails)), 400, 2, 4),
					statesReturned(4, 2, passHandoff, lintFailedWords, lintFailed)},
			},
			changes: map[int]func(*State){2: bringing(lintFails)},
		},
		{
			name:    "a second bound of a wait for the read of the head tells nothing",
			control: "tellTestingBoundOnce tells at every bound of the same report",
			start:   movedAway,
			steps: []step{
				{NewReport(200, r3), movedTaken, []Effect{readTested(1, waitOf(3)), waitBound(2, waitOf(3)),
					waitTold(3, "tests pass", "h2", WaitsForHead, headWords, "ci")}},
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{boundEvent(350, waitOf(3)), boundTold(movedTaken, 4), nil},
			},
		},
		{
			name:    "a read answered before the bound decides the wait for the read of the head, and the bound then tells nothing",
			control: "a read decides no report that waits for the head, so the bound tells of the wait; or the bound tells after the task moved back",
			start:   movedAway,
			steps: []step{
				headReport,
				{headRead(300), returnedTo(with(movedTaken, readAt(290)), 300, 2, 4), statesReturned(4, 2, passHandoff, movedWords, ciMovedFailed)},
				{boundEvent(310, waitOf(3)), fired(returnedTo(with(movedTaken, readAt(290)), 300, 2, 4)), nil},
			},
			changes: map[int]func(*State){1: readAt(290)},
		},
		{
			name:    "a read answered after the bound told the wait for the read of the head still decides",
			control: "a report whose bound told is decided no more",
			start:   movedAway,
			steps: []step{
				headReport,
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{headRead(400), returnedTo(with(boundTold(movedTaken, 4), readAt(390)), 400, 2, 5),
					statesReturned(5, 2, passHandoff, movedWords, ciMovedFailed)},
			},
			changes: map[int]func(*State){2: readAt(390)},
		},
		{
			name: "a head move that comes with ci's state at the tested head before the bound decides the wait for the read of the head, " +
				"and the bound then tells nothing",
			control: "a head move decides no report that waits for the head, so the bound tells of the wait; or the bound tells after the " +
				"task moved on",
			start: movedAway,
			steps: []step{
				headReport,
				{headMove(300), movedOn(with(movedTaken, pushed(ciEndedAs(stateYes, ""))), 300, 5),
					append([]Effect{readTested(4, waitOf(3))}, statesPassed(5, passHandoff)...)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(movedTaken, pushed(ciEndedAs(stateYes, ""))), 300, 5)), nil},
			},
			changes: map[int]func(*State){1: pushed(ciEndedAs(stateYes, ""))},
		},
		{
			name:    "a head move that comes with ci's state at the tested head after the bound told the wait for the read of the head still decides",
			control: "a report whose bound told is decided no more; or a head move decides no report",
			start:   movedAway,
			steps: []step{
				headReport,
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{headMove(400), returnedTo(with(boundTold(movedTaken, 4), pushed(ciEndedAs("no", "failed"))), 400, 2, 6),
					append([]Effect{readTested(5, waitOf(3))}, statesReturned(6, 2, passHandoff, ciFailedWords, ciFailed)...)},
			},
			changes: map[int]func(*State){2: pushed(ciEndedAs("no", "failed"))},
		},
		{
			name:    "a state event that brings ci's state before the bound decides the wait for the read of the head, and the bound then tells nothing",
			control: "a state event decides no report that waits for the head, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   movedAway,
			steps: []step{
				headReport,
				{stateEvent(300), movedOn(with(movedTaken, bringing(ciEndedAs(stateYes, ""))), 300, 4), statesPassed(4, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(movedTaken, bringing(ciEndedAs(stateYes, ""))), 300, 4)), nil},
			},
			changes: map[int]func(*State){1: bringing(ciEndedAs(stateYes, ""))},
		},
		{
			name:    "a state event that brings ci's state after the bound told the wait for the read of the head still decides",
			control: "a report whose bound told is decided no more; or a state event decides no report that waits for the head",
			start:   movedAway,
			steps: []step{
				headReport,
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{stateEvent(400), returnedTo(with(boundTold(movedTaken, 4), bringing(ciEndedAs("no", "failed"))), 400, 2, 5),
					statesReturned(5, 2, passHandoff, ciFailedWords, ciFailed)},
			},
			changes: map[int]func(*State){2: bringing(ciEndedAs("no", "failed"))},
		},
		{
			name:    "a head move that comes with the set before the bound decides the wait for the set, and the bound then tells nothing",
			control: "a head move decides no report that waits for the set, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{headMove(300), movedOn(with(setWaits, pushed(allYes)), 300, 4), append([]Effect{readTested(3, waitOf(3))}, statesPassed(4, passHandoff)...)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(setWaits, pushed(allYes)), 300, 4)), nil},
			},
			changes: map[int]func(*State){1: pushed(allYes)},
		},
		{
			name:    "a head move that comes with the set after the bound told the wait for the set still decides",
			control: "a report whose bound told is decided no more; or a head move decides no report",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{headMove(400), movedOn(with(boundTold(setWaits, 3), pushed(allYes)), 400, 5),
					append([]Effect{readTested(4, waitOf(3))}, statesPassed(5, passHandoff)...)},
			},
			changes: map[int]func(*State){2: pushed(allYes)},
		},
		{
			name:    "a read that comes with the set before the bound decides the wait for the set, and the bound then tells nothing",
			control: "a read decides no report that waits for the set, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{headRead(300), movedOn(with(setWaits, readAt(290, allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(setWaits, readAt(290, allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: readAt(290, allYes)},
		},
		{
			name:    "a read that comes with the set after the bound told the wait for the set still decides",
			control: "a report whose bound told is decided no more; or a read decides no report",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{headRead(400), movedOn(with(boundTold(setWaits, 3), readAt(390, allYes)), 400, 4), statesPassed(4, passHandoff)},
			},
			changes: map[int]func(*State){2: readAt(390, allYes)},
		},
		{
			name:    "a head move that comes with the check's state before the bound decides the wait for it, and the bound then tells nothing",
			control: "a head move decides no report that waits for a check, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{headMove(300), movedOn(with(lintWaits, pushed(allYes)), 300, 4), append([]Effect{readTested(3, waitOf(3))}, statesPassed(4, passHandoff)...)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(lintWaits, pushed(allYes)), 300, 4)), nil},
			},
			changes: map[int]func(*State){1: pushed(allYes)},
		},
		{
			name:    "a head move that comes with the check's state after the bound told the wait for it still decides",
			control: "a report whose bound told is decided no more; or a head move decides no report",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{headMove(400), returnedTo(with(boundTold(lintWaits, 3), pushed(lintFails)), 400, 2, 5),
					append([]Effect{readTested(4, waitOf(3))}, statesReturned(5, 2, passHandoff, lintFailedWords, lintFailed)...)},
			},
			changes: map[int]func(*State){2: pushed(lintFails)},
		},
		{
			name:    "a read that comes with the check's state before the bound decides the wait for it, and the bound then tells nothing",
			control: "a read decides no report that waits for a check, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{headRead(300), movedOn(with(lintWaits, readAt(290, allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(lintWaits, readAt(290, allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: readAt(290, allYes)},
		},
		{
			name:    "a read that comes with the check's state after the bound told the wait for it still decides",
			control: "a report whose bound told is decided no more; or a read decides no report",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{headRead(400), returnedTo(with(boundTold(lintWaits, 3), readAt(390, lintFails)), 400, 2, 4),
					statesReturned(4, 2, passHandoff, lintFailedWords, lintFailed)},
			},
			changes: map[int]func(*State){2: readAt(390, lintFails)},
		},
	}
}

// testingOnMainSequences is the testing move's cases of a fail of work already on main, which sends
// nothing back and tells the owner once, beside the same fail of work that is not on main.
func testingOnMainSequences() []sequence {
	const onMainWords = "the check states fail task a of LEG-7 at h2, and its work is already on main, so it is not sent back and nothing moves: " + failedWords
	onMain := with(statesTesting(unitFails), func(s *State) {
		s.PullRequest.State, s.Tasks[0].PullState = PullRequestMerged, PullRequestMerged
	})
	onMainTold := with(waitingOn(onMain, r3, "h2", 1), func(s *State) {
		s.Told = []Told{{Kind: ToldTestingOnMain, Key: "LEG-7:3:a:200"}}
	})
	const ownOnMainRefusal = "task a's own pull request is merged to main, so its work is already on main: the failure is main's, and no return " +
		"can take that work back. Pass this step (a reviewer approves the pull request first, since a review that requests changes fails the " +
		"step), and tell the architect what fails on main. Nothing was recorded."
	failOnMain := statesReport(3, func(r *Report) {
		r.Key, r.Verdict, r.Summary, r.Body = "tester-states-fail", VerdictFail, "tests fail", failBody
	})
	// onMainNotice is the owner's one notice, from effect id, that unit's fail at h2 sends nothing
	// back, since task a's work is on main.
	onMainNotice := func(id core.EffectID) Effect {
		return Effect{ID: id, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "a", Place: 3, Role: Tester,
			Phase: Testing, Summary: "tests pass", Why: onMainWords, Head: "h2", Failing: []FailingCheck{unitFailed}}}
	}
	onMainLintPasses := with(onMain, bringing(statesHeld("a", "h2", true, []string{"lint", "unit"}, yes("lint"), no("unit", "failed"))))
	bothFail := statesHeld("a", "h2", true, []string{"lint", "unit"}, no("lint", "failed"), no("unit", "failed"))
	lintPassesTold := with(waitingOn(onMainLintPasses, r3, "h2", 1), func(s *State) {
		s.Told = []Told{{Kind: ToldTestingOnMain, Key: "LEG-7:3:a:200"}}
	})
	return []sequence{
		{
			name:    "a failing check of a task whose work is on main sends nothing back and tells the owner once",
			control: "a states fail sends back work on main; or the owner is told at every decision",
			start:   onMain,
			steps: []step{
				{NewReport(200, r3), onMainTold, []Effect{{ID: 1, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "a",
					Place: 3, Role: Tester, Phase: Testing, Summary: "tests pass", Why: onMainWords, Head: "h2", Failing: []FailingCheck{unitFailed}}}}},
				{stateEvent(300), onMainTold, nil},
			},
		},
		{
			name:    "the same failing check of the same report sends a task whose work is not on main back to the implementer, naming the check",
			control: "failedOnMain reads every task as on main, so no failing check sends work back",
			start:   statesTesting(unitFails),
			steps:   []step{{NewReport(200, r3), unitFailReturned, statesReturned(1, 2, passHandoff, failedWords, unitFailed)}},
		},
		{
			name: "a fail of a task whose work is on main is refused, and the same tester's pass is then taken: the failing check moves nothing " +
				"and tells the owner once",
			control: "the fail of work on main is taken, or recorded, not refused unspent; or the refusal reaches the pass too, so no " +
				"completion of the tester is taken; or the taken pass sends work on main back, or tells the owner at every decision",
			start: onMain,
			steps: []step{
				{NewReport(150, failOnMain), refused(onMain, 1), []Effect{refuse(1, 409, "FAILED_INPUTS_ON_MAIN", ownOnMainRefusal)}},
				{NewReport(200, r3), lastAt(onMainTold, 2), []Effect{onMainNotice(2)}},
				{stateEvent(300), lastAt(onMainTold, 2), nil},
			},
		},
		{
			name:    "a new failing state of another check of a task whose work is on main tells the owner nothing more and moves nothing",
			control: "the owner is told again where a new check fails; or a second failing check sends work on main back",
			start:   onMainLintPasses,
			steps: []step{
				{NewReport(200, r3), lintPassesTold, []Effect{onMainNotice(1)}},
				{stateEvent(300), with(lintPassesTold, bringing(bothFail)), nil},
			},
			changes: map[int]func(*State){1: bringing(bothFail)},
		},
	}
}

// A tester's report that names no commit is read at the head of the task's own pull request when it
// is taken, and keeps that head: after a push moves the pull request to h3, where every check
// passes, the decision at the head move still reads h2, where lint fails, and sends the work back.
//
// The fault it catches is a decision that reads the pull request's head again, not the head the
// report was taken at.
func TestTestingReportWithNoCommitKeepsItsHeadThroughAPush(t *testing.T) {
	t.Parallel()
	noCommit := statesReport(3, func(r *Report) { r.Commit = "" })
	start := statesTesting(statesHeld("a", "h2", true, []string{"lint", "unit"}, yes("unit")))
	taken, effects := Step(start, NewReport(200, noCommit))
	if want := pending(waitingOn(start, noCommit, "h2", 2), waitOf(3)); !reflect.DeepEqual(taken, want) {
		t.Fatalf("the report left\n%s\nwant\n%s\nits row keeping h2, the pull request's head when it was taken", encoded(taken), encoded(want))
	}
	if want := []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks,
		"the move waits for the states of lint (state missing) at h2", "lint")}; !reflect.DeepEqual(effects, want) {
		t.Fatalf("the report emitted\n%s\nwant\n%s", encoded(effects), encoded(want))
	}
	pushed := with(atHead(taken, "h3", 0), func(s *State) {
		s.Tested = []TestedStates{
			statesHeld("a", "h2", true, []string{"lint", "unit"}, no("lint", "failed"), yes("unit")),
			statesHeld("a", "h3", true, []string{"lint", "unit"}, yes("lint"), yes("unit")),
		}
	})
	got, effects := Step(pushed, NewTesting(300, CauseHeadMove, TestingWait{}))
	carried := statesHandoff("tests pass", testBody)
	carried.Head = ""
	back := statesReturned(4, 2, carried, "these checks do not pass at h2: lint: no (failed)", FailingCheck{Check: "lint", State: "no", Reason: "failed"})
	back[3].Step.Commit = ""
	if want := returnedTo(pushed, 300, 2, 4); !reflect.DeepEqual(got, want) {
		t.Errorf("after the push the head move left\n%s\nwant\n%s\nthe work sent back on the states at h2", encoded(got), encoded(want))
	}
	if want := append([]Effect{readTested(3, waitOf(3))}, back...); !reflect.DeepEqual(effects, want) {
		t.Errorf("after the push the head move emitted\n%s\nwant\n%s\na read of the pull request and the return naming lint at h2", encoded(effects), encoded(want))
	}
}

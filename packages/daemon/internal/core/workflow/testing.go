package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	stateYes         = "yes"
	reasonNoResult   = "no_result"
	reasonReadFailed = "read_failed"
)

const causeReport = "report"

// ToldTestingBound is the source of the once-only notice that a testing move still waits at its
// bound.
const ToldTestingBound = "testing-wait-bound"

// ToldLateStates marks a report on a serial record that came after its task left the step, which
// the check states at its tested head decide later; ToldLateDecided marks that they have.
const (
	ToldLateStates  = "testing-late-states"
	ToldLateDecided = "testing-late-decided"
)

func statesDecide(t Task, place int64, reported Phase, r Report) bool {
	if !r.SerialKnown {
		return false
	}
	if r.Role == Tester {
		return reported == Testing
	}
	step, ok := stepAt(t, place)
	return ok && reported == StepPhase && step.Role == r.Role && testingStep(step)
}

func testingStep(step LineStep) bool {
	return step.Phase == Testing || step.Phase == StepPhase && step.Type == TypeTesting
}

// TestedHeadOf is the head the check states of r's step are read at: the commit r named, else the
// head of t's own pull request while it is open, "" where neither is known.
func TestedHeadOf(t Task, r Report) string {
	if r.Commit != "" {
		return r.Commit
	}
	if t.PullState == PullRequestOpen {
		return t.PullHead
	}
	return ""
}

func judgeStates(ts TestedStates, leavesCI bool, movedTo string) (waiting []string, failing []FailingCheck) {
	for _, check := range ts.Checks {
		state, held := checkStateOf(ts.States, check)
		switch {
		case !held:
			waiting = append(waiting, check)
		case leavesCI && state.CICase != "":
		case state.State == stateYes:
		case state.CICase != "" && !state.Ended && (state.Reason == reasonNoResult || state.Reason == reasonReadFailed):
			if movedTo == "" {
				waiting = append(waiting, check)
			} else {
				failing = append(failing, FailingCheck{Check: check, State: state.State, Reason: state.Reason, MovedTo: movedTo})
			}
		default:
			failing = append(failing, FailingCheck{Check: check, State: state.State, Reason: state.Reason})
		}
	}
	return waiting, failing
}

func notEnded(ts TestedStates, waiting []string) []string {
	var checks []string
	for _, check := range waiting {
		if _, held := checkStateOf(ts.States, check); held {
			checks = append(checks, check)
		}
	}
	return checks
}

func checkStateOf(states []CheckState, check string) (CheckState, bool) {
	for _, s := range states {
		if s.Check == check {
			return s, true
		}
	}
	return CheckState{}, false
}

func testedStatesOf(tested []TestedStates, task, head string) (TestedStates, bool) {
	for _, ts := range tested {
		if ts.Task == task && ts.Head == head {
			return ts, true
		}
	}
	return TestedStates{}, false
}

func formerHead(t Task, row Row, tested string) (string, bool) {
	if t.PullState != PullRequestOpen || t.PullHead == "" || t.PullHead == tested {
		return "", false
	}
	return t.PullHead, t.PullSentAt > row.Completed
}

// StandingTester is the tester's row and run of the step t stands at where its report waits on the
// check states, or the row and run of the plan role whose step that is, whatever else t waits for:
// t runs at a step of the type testing (testingStep), that step's row is completed with a serial
// and no verdict, and t waits neither on its attestation, which a decided report holds at its gate,
// nor on a verifying, which the return of a task's inputs holds it at in place of that wait
// (returnLacking) and leaves only back to it. Its bound belongs to the report, so a report stands
// through t's wait for its join, and the bound tells the owner even then.
func StandingTester(s State, t Task) (Row, Run, bool) {
	step, ok := stepAt(t, t.At)
	if !ok || t.State != TaskRunning || t.Wait == WaitAttestation || t.Wait == WaitVerifying || !testingStep(step) {
		return Row{}, Run{}, false
	}
	row, held := rowOf(s.Rows, t.ID, t.At, step.Role)
	if !held || row.Completed == 0 || !row.SerialKnown || row.Verdict != "" {
		return Row{}, Run{}, false
	}
	entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
	return row, entry, true
}

func testingWaitOf(t Task, row Row, entry Run, head string) TestingWait {
	return TestingWait{Task: t.ID, Entry: entry.Entry, Completed: row.Completed, Record: row.Record, Serial: row.Serial, Tested: head,
		Repo: t.PullRepo, Number: t.PullNumber}
}

func (st *stepping) decideTesting(ti int, cause string) bool {
	t := st.s.Tasks[ti]
	row, entry, ok := StandingTester(st.s, t)
	if !ok {
		return false
	}
	head := row.TestedHead
	if head == "" {
		if cause == causeReport {
			st.tellTestingBoundOnce(t, row, entry, testingMove{WaitsFor: WaitsForTestedHead, Record: row.Record})
		}
		return false
	}
	if t.Wait != "" {
		if cause == causeReport {
			st.askTestingBound(testingWaitOf(t, row, entry, head))
		}
		return false
	}
	former, observed := formerHead(t, row, head)
	owesRead := former != "" && !observed && !st.s.LeavesCI
	if owesRead && (cause == causeReport || cause == CauseHeadMove) {
		st.emit(Effect{Kind: EffectReadTestedHead, Wait: testingWaitOf(t, row, entry, head)})
	}
	ts, held := testedStatesOf(st.s.Tested, t.ID, head)
	var move testingMove
	switch {
	case !held || !ts.FenceReached:
		move = testingMove{Head: head, WaitsFor: WaitsForFence, Serial: row.Serial, Record: row.Record}
	case !ts.SetKnown:
		move = testingMove{Head: head, WaitsFor: WaitsForSet}
	default:
		movedTo := ""
		if observed {
			movedTo = former
		}
		waiting, failing := judgeStates(ts, st.s.LeavesCI, movedTo)
		switch {
		case len(waiting) > 0:
			move = testingMove{Head: head, WaitsFor: WaitsForChecks, Waiting: waiting, NotEnded: notEnded(ts, waiting)}
			if owesRead {
				if atFormer, _ := judgeStates(ts, st.s.LeavesCI, former); len(atFormer) == 0 {
					move.WaitsFor, move.Recorded = WaitsForHead, former
				}
			}
		case len(failing) > 0:
			move = testingMove{Head: head, Failing: failing}
		}
	}
	if move.WaitsFor != "" {
		if cause == causeReport {
			st.askTestingBound(testingWaitOf(t, row, entry, head))
		}
		st.testingWaits(t, row, entry, cause, move)
		return false
	}
	st.settleTesterEvidence(ti, row, entry, len(move.Failing) > 0)
	stands := standing(t)
	word, _ := handoffOf(stands)
	carried := Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
		Summary: row.Summary, Body: row.Report, Record: row.Record}
	ended, worked := endingOf(st.s, st.s.Tasks[ti], stands, row, entry)
	st.s.MovedAt = st.at
	if len(move.Failing) == 0 {
		st.moveOn(ti, carried, ended, worked)
		return true
	}
	why := move.sentence()
	ended.Why, ended.Head, ended.Failing = why, move.Head, move.Failing
	if st.recordNamedMergedDefects(t, row, statesFailed(st.s, t, row)) {
		st.goesOnFailed(ti, carried, ended, worked)
		return true
	}
	st.returnWork(ti, namedReturn(st.s.Issue, st.s.Tasks[ti], row), carried, why, ended, worked)
	return true
}

func (st *stepping) askTestingBound(w TestingWait) {
	st.emit(Effect{Kind: EffectWaitBound, Wait: w})
}

func (st *stepping) testingWaits(t Task, row Row, entry Run, cause string, move testingMove) {
	switch {
	case cause == causeReport:
	case cause == CauseHeadUnread && move.WaitsFor == WaitsForHead:
		move.WaitsFor = WaitsForHeadUnread
	case cause == CauseWaitBound:
		if move.WaitsFor == WaitsForFence {
			move.WaitsFor = WaitsForFenceUnmet
		} else {
			move.Bound = true
		}
		st.tellTestingBoundOnce(t, row, entry, move)
		return
	default:
		return
	}
	st.tellTestingWait(t, row, move)
}

func (st *stepping) tellTestingBoundOnce(t Task, row Row, entry Run, move testingMove) {
	told := Told{Kind: ToldTestingBound, Key: testingReportKey(st.s, t, row)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	st.tellTestingWait(t, row, move)
}

func testingReportKey(s State, t Task, row Row) string {
	return fmt.Sprintf("%s:%d:%s:%d", s.Issue, s.Generation, t.ID, row.Completed)
}

func (st *stepping) tellTestingWait(t Task, row Row, move testingMove) {
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePhaseFinished, Task: t.ID, Place: t.At, Role: row.Role,
		Phase: standing(t), Summary: row.Summary, Why: move.sentence(), Head: move.Head, WaitsFor: move.WaitsFor, Waiting: move.Waiting}})
}

func statesFailed(s State, t Task, row Row) []string {
	inputs := attestedInputs(s, t, t.At)
	if !isStepPlace(t, t.At) || len(inputs) == 0 {
		return []string{t.ID}
	}
	if len(row.FailedTasks) > 0 {
		return row.FailedTasks
	}
	return inputs
}

func namedReturn(issue string, t Task, row Row) int64 {
	if row.ReturnTo <= 0 || returnRefusal(issue, t, t.At, Testing, row.ReturnTo) != "" {
		return 0
	}
	return row.ReturnTo
}

func (st *stepping) settleTesterEvidence(ti int, row Row, entry Run, fails bool) {
	t := st.s.Tasks[ti]
	cloned := false
	for i, a := range st.s.Evidence {
		if a.Attester != t.ID || a.Position != t.At || a.Verdict != "" {
			continue
		}
		verdict := VerdictPass
		if fails && (len(row.FailedTasks) == 0 || slices.Contains(row.FailedTasks, a.Task)) {
			verdict = VerdictFail
		}
		a.Verdict = verdict
		if !cloned {
			st.s.Evidence, cloned = slices.Clone(st.s.Evidence), true
		}
		st.s.Evidence[i] = a
	}
}

func testingEvent(s State, at core.Time, e TestingEvent) (State, []Effect) {
	st := &stepping{s: s, at: at}
	moved := false
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		row, entry, ok := StandingTester(st.s, t)
		if !ok {
			continue
		}
		if e.Cause == CauseHeadUnread || e.Cause == CauseWaitBound {
			w := e.Wait
			if w.Task != t.ID || w.Completed != row.Completed || w.Record != row.Record || w.Serial != row.Serial {
				continue
			}
		}
		if t.Wait != "" {
			if e.Cause == CauseWaitBound {
				st.tellTestingBoundOnce(t, row, entry, testingMove{Head: row.TestedHead, WaitsFor: WaitsForTaskWait, Recorded: t.Wait, Bound: true})
			}
			continue
		}
		if st.decideTesting(ti, e.Cause) {
			moved = true
		}
	}
	st.decideLateTesters()
	if moved {
		st.settleAttestations()
	}
	return st.s, st.effects
}

func lateStatesKey(s State, row Row) string {
	return fmt.Sprintf("%s:%d:%s:%d:%d", s.Issue, s.Generation, row.Task, row.Place, row.Completed)
}

// LateTesters are the rows of reports on serial records that came after their task left the step
// and that the check states at their tested heads have not decided yet.
func LateTesters(s State) []Row {
	var late []Row
	for _, row := range s.Rows {
		if !row.SerialKnown || row.Completed == 0 || row.TestedHead == "" {
			continue
		}
		key := lateStatesKey(s, row)
		if slices.Contains(s.Told, Told{Kind: ToldLateStates, Key: key}) && !slices.Contains(s.Told, Told{Kind: ToldLateDecided, Key: key}) {
			late = append(late, row)
		}
	}
	return late
}

// decideLateTesters judges each late report once its check states are all held: a failure records
// the defect of each merged input it names, as a late failed verdict does, and nothing moves.
func (st *stepping) decideLateTesters() {
	for _, row := range LateTesters(st.s) {
		t, ok := taskOf(st.s.Tasks, row.Task)
		if !ok {
			continue
		}
		ts, held := testedStatesOf(st.s.Tested, t.ID, row.TestedHead)
		if !held || !ts.FenceReached || !ts.SetKnown {
			continue
		}
		waiting, failing := judgeStates(ts, st.s.LeavesCI, "")
		if len(waiting) > 0 {
			continue
		}
		st.s.Told = putTold(st.s.Told, Told{Kind: ToldLateDecided, Key: lateStatesKey(st.s, row)})
		if len(failing) > 0 {
			st.recordDefectsOnMain(t, row, lateStatesFailed(st.s, t, row))
		}
	}
}

func lateStatesFailed(s State, t Task, row Row) []string {
	inputs := attestedInputs(s, t, row.Place)
	switch {
	case len(inputs) == 0:
		return []string{t.ID}
	case len(row.FailedTasks) > 0:
		return row.FailedTasks
	}
	return inputs
}

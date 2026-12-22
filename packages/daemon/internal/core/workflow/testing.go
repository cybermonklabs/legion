package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The words of a check state the testing decision reads, as Dispatch publishes them in
// check.state_changed.
const (
	stateYes = "yes"
	// reasonNoResult is a check with no result at the head.
	reasonNoResult = "no_result"
	// reasonReadFailed is a state Dispatch published because a read it needed failed.
	reasonReadFailed = "read_failed"
)

// causeReport is the cause of the testing decision the tester's report makes itself, which no
// testing event carries.
const causeReport = "report"

// ToldTestingOnMain and ToldTestingBound are the sources of the once-only notices that the check
// states fail work already on main, and that a testing move still waits at its bound.
const (
	ToldTestingOnMain = "testing-failure-on-main"
	ToldTestingBound  = "testing-wait-bound"
)

// statesDecide says whether r, a report r's role sends of a step at testing, is decided by the
// check states: a tester's report whose test record carries a serial.
func statesDecide(r Report) bool {
	return r.Role == Tester && r.SerialKnown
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

// judgeStates judges the states held at the tested head of each check of its set, in the set's
// order: a check passes when it reads yes. A check with no state waits. With leavesCI, a check
// whose state names a CI case is not judged. A CI check whose job has not ended and whose state
// names no result waits at the current head, and fails at a former head (movedTo set), since no
// result of the tested head may come once the pull request left it. Every other state that is not
// yes fails.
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

// notEnded is each check of waiting whose state ts holds: judgeStates waits on a held state only
// where it is a CI check whose job has not ended.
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

// formerHead is the head t's own pull request stands at where it is open at another head than
// tested, and "" otherwise; observed says a GitHub read of that head was answered after the
// tester's report (t.PullReadAt after row.Completed), so the pull request left the tested head. A
// recorded head with no such read proves nothing: the tester's own cleanup push can have moved the
// pull request before its synchronize arrived.
func formerHead(t Task, row Row, tested string) (string, bool) {
	if t.PullState != PullRequestOpen || t.PullHead == "" || t.PullHead == tested {
		return "", false
	}
	return t.PullHead, t.PullReadAt > row.Completed
}

// standingTester is the tester's row and run of the step t stands at where its report waits on the
// check states, whatever else t waits for: t runs at a step of testing, that step's row is completed
// with a serial and no verdict, and t waits neither on its attestation, which a decided report holds
// at its gate, nor on a verifying, which the return of a task's inputs holds it at in place of that
// wait (returnLacking) and leaves only back to it. Its bound belongs to the report, so a report
// stands through t's wait for its join, and the bound tells the owner even then.
func standingTester(s State, t Task) (Row, Run, bool) {
	step, ok := stepAt(t, t.At)
	if !ok || t.State != TaskRunning || t.Wait == WaitAttestation || t.Wait == WaitVerifying || step.Phase != Testing {
		return Row{}, Run{}, false
	}
	row, held := rowOf(s.Rows, t.ID, t.At, step.Role)
	if !held || row.Completed == 0 || !row.SerialKnown || row.Verdict != "" {
		return Row{}, Run{}, false
	}
	entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
	return row, entry, true
}

// waitingTester is a standing report (standingTester) whose task waits on nothing else: the only
// report the check states decide.
func waitingTester(s State, t Task) (Row, Run, bool) {
	row, entry, ok := standingTester(s, t)
	if !ok || t.Wait != "" {
		return Row{}, Run{}, false
	}
	return row, entry, true
}

// testingWaitOf names the report row of t's step, of entry, at the tested head, for the effects
// that ask for a read or a bound and for the events that end them.
func testingWaitOf(t Task, row Row, entry Run, head string) TestingWait {
	return TestingWait{Task: t.ID, Entry: entry.Entry, Completed: row.Completed, Record: row.Record, Serial: row.Serial, Tested: head,
		Repo: t.PullRepo, Number: t.PullNumber}
}

// decideTesting decides the testing move of the task at index ti, whose tester's report waits on
// the check states, for cause. It waits until the record holds every state event of the issue
// through the report's serial (the fence), then until a set of checks is held at the tested head,
// then until every judged check is conclusive (judgeStates). It passes when every judged check
// reads yes, and otherwise sends the work back naming each check that does not pass: to the step
// the report named where the task's walk still takes it, else by the walk's default. A task whose
// work is already on main is not sent back: its failing checks move nothing, and the owner is told
// once. Where the pull request stands at another head that no read answered after the report, and
// the move reads CI checks, it asks for a read of the pull request at the report and at a head move.
// A move that waits at the report asks for the bound of its wait and holds it pending (WaitBounds),
// so that the owner hears of a wait that no event of Dispatch or GitHub ends. A wait tells the owner
// at the report, at the end of the read where it still waits for the head, and at the bound where it
// still waits for anything; nothing else tells. A report with no tested head asks for no bound: it
// tells the owner at once, and that tell counts as the bound's (ToldTestingBound), since nothing can
// end that wait. A report taken while its task waits for its agent or its join decides nothing, and
// asks its bound all the same. It answers whether it moved the task.
func (st *stepping) decideTesting(ti int, cause string) bool {
	t := st.s.Tasks[ti]
	row, entry, ok := standingTester(st.s, t)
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
			if atFormer, _ := judgeStates(ts, st.s.LeavesCI, former); owesRead && len(atFormer) == 0 {
				move.WaitsFor, move.Recorded = WaitsForHead, former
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
	if len(move.Failing) > 0 {
		if failed, main := st.failedOnMain(t, row); main {
			st.tellTestingOnMain(t, row, entry, move, failed)
			return false
		}
	}
	st.settleTesterEvidence(ti, row, entry, len(move.Failing) > 0)
	word, _ := handoffOf(Testing)
	carried := Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
		Summary: row.Summary, Body: row.Report}
	ended, worked := endingOf(st.s, st.s.Tasks[ti], Testing, row, entry)
	st.s.MovedAt = st.at
	if len(move.Failing) == 0 {
		st.moveOn(ti, carried, ended, worked)
		return true
	}
	ended.Why, ended.Head, ended.Failing = move.sentence(), move.Head, move.Failing
	st.returnWork(ti, namedReturn(st.s.Issue, st.s.Tasks[ti], row), carried, move.sentence(), ended, worked)
	return true
}

// askTestingBound asks the bound of the report w names and holds it pending (WaitBounds).
func (st *stepping) askTestingBound(w TestingWait) {
	st.emit(Effect{Kind: EffectWaitBound, Wait: w})
	st.s.WaitBounds = append(slices.Clone(st.s.WaitBounds), w)
}

// testingWaits holds the task in testing for move, decided by cause, telling the owner of the
// wait at the report, at the end of the read where the move still waits for the head, and once at
// the bound of the wait (ToldTestingBound, keyed by the report): a second bound of the same wait
// tells nothing, so no bound repeats the notice. Any other decision tells nothing.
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

// tellTestingBoundOnce tells the owner of move once for the report of row (ToldTestingBound, keyed
// by that report): the tell of the wait's bound, or the tell at a report that has no tested head,
// which stands in for it.
func (st *stepping) tellTestingBoundOnce(t Task, row Row, entry Run, move testingMove) {
	told := Told{Kind: ToldTestingBound, Key: testingReportKey(st.s, t, row)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	st.tellTestingWait(t, row, move)
}

// testingReportKey names one tester's report of t's step for a once-only notice: the issue, its
// generation, the task and the time the report was taken. It names no run's entry: a new run of
// the step, such as the agent's next hand-off, leaves the report that waits as it is, so its bound
// stays its own.
func testingReportKey(s State, t Task, row Row) string {
	return fmt.Sprintf("%s:%d:%s:%d", s.Issue, s.Generation, t.ID, row.Completed)
}

// tellTestingWait tells the owner of move in the tester's phase-finished notice: the tester's
// summary, the move's sentence as its reason, and its head, wait and waiting checks as fields.
func (st *stepping) tellTestingWait(t Task, row Row, move testingMove) {
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePhaseFinished, Task: t.ID, Place: t.At, Role: row.Role,
		Phase: Testing, Summary: row.Summary, Why: move.sentence(), Head: move.Head, WaitsFor: move.WaitsFor, Waiting: move.Waiting}})
}

// failedOnMain says whether a fail of the check states would send back only work that is already
// on main: the task's own, or every input the report names as failed (every input it attests,
// where it names none). No step changes such work except to close it, so the fail moves nothing,
// as the same report with a fail verdict is refused (attestationOf, FAILED_INPUTS_ON_MAIN). It
// names the failed inputs, none where the task's own work is on main.
func (st *stepping) failedOnMain(t Task, row Row) ([]string, bool) {
	if onMain(t) {
		return nil, true
	}
	if !st.s.Attests || !isStepPlace(t, t.At) {
		return nil, false
	}
	failed := row.FailedTasks
	if len(failed) == 0 {
		failed = attestedInputs(st.s, t, t.At)
	}
	return failed, onMainFailure(st.s, failed)
}

// tellTestingOnMain tells the owner once, for the report of row, that the check states fail work
// that is already on main (the task's own, or its failed inputs), which therefore moves nothing.
func (st *stepping) tellTestingOnMain(t Task, row Row, entry Run, move testingMove, failed []string) {
	told := Told{Kind: ToldTestingOnMain, Key: testingReportKey(st.s, t, row)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePhaseFinished, Task: t.ID, Place: t.At, Role: row.Role,
		Phase: Testing, Summary: row.Summary, Why: testingOnMainWords(st.s.Issue, t.ID, failed, move), Head: move.Head, Failing: move.Failing}})
}

// namedReturn is the step the tester's report named for a fail (row.ReturnTo) where t's walk still
// takes it from the testing step t stands at, and 0 otherwise, which leaves the walk's default.
func namedReturn(issue string, t Task, row Row) int64 {
	if row.ReturnTo <= 0 || returnRefusal(issue, t, t.At, Testing, row.ReturnTo) != "" {
		return 0
	}
	return row.ReturnTo
}

// settleTesterEvidence decides the evidence the tester's report of the step of the task at index
// ti kept pending (verdict ""): every input passes on a pass; on a fail, the inputs the report named
// fail, or every input where it named none. It reads the attester's pending rows at that step of
// any entry: only the standing report keeps rows pending, and a later run of the step, which
// leaves that report standing, has a later entry.
func (st *stepping) settleTesterEvidence(ti int, row Row, entry Run, fails bool) {
	t := st.s.Tasks[ti]
	for i, a := range st.s.Evidence {
		if a.Attester != t.ID || a.Position != t.At || a.Verdict != "" {
			continue
		}
		verdict := VerdictPass
		if fails && (len(row.FailedTasks) == 0 || slices.Contains(row.FailedTasks, a.Task)) {
			verdict = VerdictFail
		}
		a.Verdict = verdict
		st.s.Evidence = slices.Clone(st.s.Evidence)
		st.s.Evidence[i] = a
	}
}

// testingEvent decides again the testing move of each task whose tester's report waits on the
// check states, in task order, for e's cause. The end of a read and a wait's bound act only on the
// task their wait names, and only while that wait's report still stands: taken at the same time, on
// the same record and serial; a later run of the step leaves the report as it is. A report stands
// through its task's wait for its agent or its join, which no cause decides; its bound then tells
// the owner once what the task waits for. It settles attestations only where a decision moved a
// task. A wait's bound also drops that wait from the pending bounds, whatever it decided, since
// its timer fired; no decision at a bound asks a bound, so the drop comes last.
func testingEvent(s State, at core.Time, e TestingEvent) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if e.Cause == CauseMergeReturn {
		st.ciMergeReturn(e.Wait)
		return st.s, st.effects
	}
	if e.Cause == CauseCIReview {
		st.ciReviewResult(e.Wait.Task)
		return st.s, st.effects
	}
	if e.Cause == CauseCIStepReturn {
		st.ciStepReturn(e.Wait)
		return st.s, st.effects
	}
	st.settleCI()
	moved := false
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		row, entry, ok := standingTester(st.s, t)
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
	if moved || st.s.LeavesCI {
		st.settleAttestations()
	}
	if e.Cause == CauseWaitBound {
		st.s.WaitBounds = slices.DeleteFunc(slices.Clone(st.s.WaitBounds), func(w TestingWait) bool { return w == e.Wait })
	}
	return st.s, st.effects
}

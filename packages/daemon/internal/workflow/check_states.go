package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The words of a check state the testing move reads, as Dispatch publishes them in
// check.state_changed (intake.DispatchCheckState).
const (
	// stateYes is a check that passes at the head, as record spells it.
	stateYes = record.StateYes
	// reasonNoResult is a check with no result at the head.
	reasonNoResult = "no_result"
	// reasonReadFailed is a state Dispatch published because a read it needed failed.
	reasonReadFailed = "read_failed"
)

// testingJudgement is what the states the daemon holds at the tested head say of each check of the
// head's set that the judgement reads (judgeStates): the checks whose state the move waits for, and
// each check that does not pass with why, as the implementer's task and the architect's notice name
// it. A judgement with neither passes.
type testingJudgement struct {
	// Waiting is each check whose state is not conclusive: one with no state, which may yet name
	// the case of a CI job, so a judgement that leaves those out leaves it out only once its
	// state does; or, in a run that takes no fix, one a CI job runs whose job is not known to have
	// ended at the head, or whose end Dispatch could not read (cicase.NotEnded), while its state
	// names no result (no_result, read_failed) and the pull request has not moved away from the
	// tested head.
	Waiting []string
	// Failing is each check judged that does not read yes and that the move does not wait for,
	// with its state and reason. A CI check that would wait at the current head instead fails at
	// a former head, and names the head the pull request moved to.
	Failing []record.FailingCheck
}

// judgeStates judges the states the daemon holds of the head's checks, and is the one place the
// rule of a passing check is written: a check passes when it reads yes at its head, whichever
// results Dispatch counted for it. Every check of the head's set is judged in the set's order, and
// a state of a check outside the set is no part of it, so a check removed from the Verification
// document holds nothing. A check with no state waits: it has no state it ends at, and it is not
// known yet whether a CI job runs it, since Dispatch tells that only in a state, by naming the
// job's case (ci_case) there.
//
// leaveCI leaves out each check a CI job runs, the one whose held state names its job's case,
// whatever that state is: its failure is the fix's or the owner's (fixRule), or reaches the
// implementer by its own message where no fix takes it (tellCIFailure), and the end of the task
// holds it until it passes at the task's head (retroHold), so the testing step judges only the
// checks that no CI job runs. The move passes it for a run that takes a fix
// (record.Store.RunFixesCI, decideTesting), and for every run where the engine leaves those checks
// out (Config.TestingLeavesCI, which the daemon wires false): a run that takes none has no fix to
// answer such a failure and no hold at its end to catch it, so it reads every check, the ones a CI
// job runs among them.
//
// Reading every check, one a CI job runs whose job is not known to have ended at the head waits
// as well while its state names no result: no_result, or read_failed where Dispatch could not
// read the job. A job is not known to have ended where it has not, or where Dispatch could not
// read its end (cicase.NotEnded: its run has not concluded, no run of its name is on the head,
// Dispatch holds no head to read at, GitHub did not answer, a result of the job named no repository
// Dispatch could resolve, or the read had not started when its batch's bound ended), or where its
// case is one this daemon does not know, which a Dispatch released after it can publish
// (cicase.Known). At the current head the move sends such a check back only once its job ended
// there without a pass. If movedTo is set, the pull request is at that different head, and the
// move reads the waiting CI check as not passed: Dispatch's CI reconcile pass reads only the
// current head, so the result at the tested head may never come. No state at movedTo counts here.
// The move sets movedTo only where a GitHub read answered after the tester's completion found the
// pull request at that head (formerHead): a different head the record holds with no such read
// leaves the check waiting, and the move owes that read (decideTesting). A fail or a pass and a
// fail is a fail whatever its CI run says.
//
// Every other state of a check judged is conclusive, and one that is not yes fails: a fail, a pass
// and a fail, and a state Dispatch published because a read it needed failed (read_failed) of a
// check no CI job runs, which is a state of the check all the same. false is no set held at the
// head, which judges nothing.
func judgeStates(head record.HeadStates, leaveCI bool, movedTo string) (testingJudgement, bool) {
	if head.Checks == nil {
		return testingJudgement{}, false
	}
	var judgement testingJudgement
	for _, check := range head.Checks {
		state, held := head.States[check]
		switch {
		case !held:
			judgement.Waiting = append(judgement.Waiting, check)
		case leaveCI && state.CICase != "":
			continue
		case state.State == stateYes:
			continue
		case state.CICase != "" && !cicase.Ended(state.CICase) && (state.Reason == reasonNoResult || state.Reason == reasonReadFailed):
			if movedTo == "" {
				judgement.Waiting = append(judgement.Waiting, check)
			} else {
				judgement.Failing = append(judgement.Failing, record.FailingCheck{Check: check, State: state.State, Reason: state.Reason, MovedTo: movedTo})
			}
		default:
			judgement.Failing = append(judgement.Failing, record.FailingCheck{Check: check, State: state.State, Reason: state.Reason})
		}
	}
	return judgement, true
}

// formerHead is the head the record holds the pull request open at, pr.HeadSHA, where that is not
// tested, the head the tester tested, and "" where the pull request is not open, names no head or
// stands at tested. observed says that the record's newest GitHub read of that head was answered
// after the tester's completion (pr.StateReadAt after row.CompletedAt). Every move of the head and
// every reopen clears StateReadAt, so a read time is always of the head the record holds, and a
// read answered after the completion found the pull request there once the tester was done: it
// left the tested head. A recorded head with no such read proves nothing, since the tester's own
// cleanup push can have moved the pull request on GitHub while its synchronize has not arrived
// yet. No history of the head is read.
//
// One window stays open: a read sent before the tester's cleanup push and answered after its
// completion carries an answer time after the completion and can still show the head before the
// push. It needs a GitHub answer slower than the tester's push, its test record and its completion
// together, and each read is bounded at 30 seconds (the daemon's issueRead). Closing it would need
// the time each read was sent, kept beside StateReadAt.
func formerHead(pr *record.PullRequest, row record.PhaseRow, tested string) (head string, observed bool) {
	if pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA == "" || pr.HeadSHA == tested {
		return "", false
	}
	return pr.HeadSHA, pr.StateReadAt.After(row.CompletedAt)
}

// testedHead is where the testing move reads the states: the commit the tester's completion
// reported, the head its test record names, in the repository of the pull request on record. The
// record is the one witness of the head the tester tested: the pull request's head can have moved
// while the tester worked (a merge forward asked of the implementer while the issue stays in
// testing, say), so the move never substitutes that head for the one the tester recorded. The
// route refuses a completion of testing that names no commit where its record carries a serial.
// The repository is the recorded identity, spelled as the record spells it: decideTesting reads
// the states under its key (ghrepo.Renames.CanonicalKey).
func testedHead(issue record.Issue, row record.PhaseRow, pr *record.PullRequest) (repo, head string) {
	repo, head = issue.Repo, row.HandoffCommit
	if pr != nil {
		repo = pr.Repo
	}
	return repo, head
}

// completedTestAt is the head at which a testing move waits on Dispatch's check states alone for
// role, and "" where it does not: role is the tester, its step runs as testing (at, the phase the
// copy of issue read for the step's task stands in), and the tester completed that step at the
// head it tested (testedHead) naming its test record's check states serial. Each later state
// event decides the move (checkState) and nothing more of the tester is owed. A completion the
// route takes in testing names its head where its record carries a serial, and one whose record
// carries none is decided by its verdict at once (verdictMove), so an empty head or no serial here
// means no completion the states decide stands. This is the rule for both readers of a tester's
// claim that ended: the failure that holds nothing (claimFailed's holdsNothingFor) and the report
// of the claims nothing will wake (Stranded). The row read is the tester's row of the step at
// place of task (record.StepRowOf), which for a run with no plan rows, task "" and place 0, is the
// tester's row of no step. It reads the rows only where role is the tester and at is testing, so a
// reader that asks it of many claims reads them for those alone.
func completedTestAt(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, at phase.Phase, task string, place int, role claim.Role) (string, error) {
	if role != claim.RoleTester || at != phase.Testing {
		return "", nil
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	row, _ := record.StepRowOf(rows, claim.RoleTester, task, place)
	if row.StatesSerial == nil {
		return "", nil
	}
	_, head := testedHead(issue, row, nil)
	return head, nil
}

// rowStepOf is the task and the place of the step w's task stands at, as completedTestAt reads
// them: "" and 0 for a run with no plan rows, which reads the role's row now, and 0 for a task
// at no step.
func rowStepOf(w Walk) (string, int) {
	if !w.Stored {
		return "", 0
	}
	if w.Place.Kind != record.PlaceStep {
		return w.Task, 0
	}
	return w.Task, w.Place.Position
}

// testingCause is the fact that decides a testing move (decideTesting). It says whether a wait
// tells the architect (testingWaits) and whether the move writes the read of the pull request it
// owes.
type testingCause int

const (
	// atTesterCompletion is the tester's completion of testing.
	atTesterCompletion testingCause = iota
	// atStateEvent is a check state event of the issue (checkState).
	atStateEvent
	// atHeadMove is a pull request event that moved its head: a synchronize or a reopen.
	atHeadMove
	// atHeadRead is a GitHub read of the pull request at the head the record holds
	// (mergeability).
	atHeadRead
	// atHeadUnread is the end, at its bound, of the read the move owed with no read GitHub
	// answered (testingHeadUnread).
	atHeadUnread
	// atFenceBound is the bound of the wait for the check states through the test record's serial
	// coming due with those states still not held (testingFenceUnmet).
	atFenceBound
)

// testingHeadReadAfter is how long after the move that owes it the read of the pull request
// (record.TestingHeadRead) is due. The read the tester's completion or a head move asks for of its
// own is made within it as a rule, and the row then finishes with no read.
const testingHeadReadAfter = 30 * time.Second

// testingFenceWait is how long the testing move waits for the check states through the serial of
// the tester's test record before it tells the architect they have not arrived (testingFenceUnmet).
// It is StrandedReleaseWake, the daemon's bound for a wait that has stopped being news and needs a
// person or an agent to act: no second ten minutes of its own.
const testingFenceWait = StrandedReleaseWake

// decideTesting moves s's task out of testing by the states the daemon holds of its issue's
// checks at the tested head, the tester's completion row being row, the tester's row of the step
// the task stands at, and pr the pull request of the task. Nothing of Dispatch is read here: the
// states arrive as check.state_changed events (checkState), which the workflow holds whether or
// not the issue is recorded yet, and the serial of the tester's test record came with its
// completion (api's handoffRecord).
//
// One source decides each completion, and the record its tester wrote chooses it. A record that
// carries a check states serial is decided by the states, as below. A record that carries none
// means Dispatch published no state of that head, and the tester's verdict decides instead
// (verdictMove), with or without a tested head, which the route takes in its place (api's
// handoffRecord, TESTER_VERDICT_REQUIRED). The route refuses a completion of testing whose record
// carries a serial and names no head. If such a row reaches the move, it reads no state, moves
// nothing and sends no notice; the completion's committed fact warns once. With a tested head and
// a serial the move waits until the daemon holds every state event of the issue from serial 1
// through the record's (record.Store.StatesFenceReached), since each event the tester's results
// caused has a serial at
// or below it: below that fence the states held may be the ones from before those results, or
// lack a state an earlier event set and no later one replaced. A Dispatch that wrote the serial
// but never sends an event through it would leave that wait with nobody told, so the wait that
// starts at the tester's completion writes a durable bound (record.TestingFenceBound), due
// testingFenceWait later, at which the architect is told once and nothing moves
// (testingFenceUnmet). At
// the fence it decides only once every check it reads holds a conclusive state there
// (judgeStates: the checks that no CI job runs in a run that takes a fix
// (record.Store.RunFixesCI) and where Config.TestingLeavesCI is on, and every check, those a CI
// job runs among them, in a run that takes none, as the daemon wires it): a head with no set held,
// or a check the judgement waits for, a check with no
// state among them, moves nothing, whatever the other checks read, since a later state of the
// waiting check changes what the task must name. The move reads only the tested head.
//
// A not-ended CI check at the tested head sends the task back only when the pull request left
// that head: the record holds it open at another head, and a GitHub read of it was answered after
// the tester's completion (formerHead). A different recorded head alone does not prove that, since
// the tester may have completed at a cleanup head whose synchronize has not arrived yet, so the
// move waits for such a read. It does not trust a read to come: where the move reads CI checks, at
// the tester's completion or at a move of the pull request's head, it writes a durable read of
// the pull request (record.TestingHeadRead), due testingHeadReadAfter later, which finishes with
// no read once another read has decided, reads GitHub again on a failure, and at its bound
// applies intake.TestingHeadUnread (testingHeadUnread). A wait whose only waiting checks are the
// CI checks such a read could fail waits for the head (waitsForHead). A read of the pull request
// at the head the record holds decides the move again (mergeability), as a synchronize or a reopen
// that moves the head does. A read sent before the tester's cleanup push and answered after its
// completion can still show the head before the push; formerHead says why that window is left.
//
// When every check passes, the task moves to its next step, and the step the completion named for
// its task to return to (row.ReturnTo) is not used,
// which the log says once, when the pass moves the task out of testing. Otherwise the work goes
// back, the task naming each check it reads that does not pass with its state and its reason: to
// the step the completion named (namedReturn), or, where it named none, by the walk's default,
// the first implementation step before the tester (transition's returnOf), implementing for a run
// with no plan rows. Each wait and each move back is one testingMove, which writes the words of
// the task of the step the work goes back to and the architect's notice and the notice's fields
// from the same values. by is the fact deciding: the tester's completion tells the architect of a
// wait, in one phase-finished notice that names what the move waits for, and so does the end of
// the owed read with no read where the move still waits for the head (testingWaits); each other
// fact that leaves the move waiting tells nothing more.
//
// At a join of the tester's step with others (record.PlanStep.Together, tester+reviewer), a
// tester whose record carries a serial completes with no verdict as at a step of its own, and the
// move waits and owes its read the same way. Its decision moves nothing by itself: it is the
// report of the tester's step (reportJoined, naming the step the completion named only for a
// fail), and the join moves once each of its steps has reported, judging the tester's step again
// on the states held then (settleJoin, judgeTested).
func (e *Engine) decideTesting(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by testingCause) error {
	issue := s.issue
	if row.StatesSerial == nil {
		return e.verdictMove(ctx, tx, s, row, pr, by)
	}
	_, head := testedHead(issue, row, pr)
	if head == "" {
		if by == atTesterCompletion {
			e.warnOnCommit(ctx, "workflow: the testing move has a check states serial and no tested head; the completion route refuses such a completion", "issue", issue.Key)
		}
		return nil
	}
	judged, err := e.judgeTested(ctx, tx, issue, row, pr)
	if err != nil {
		return err
	}
	if judged.owesRead && (by == atTesterCompletion || by == atHeadMove) {
		read := record.TestingHeadRead{Repo: pr.Repo, Number: pr.Number, Task: row.StepTask, Entry: row.Entry, Tested: head, CompletedAt: row.CompletedAt.Truncate(time.Microsecond)}
		if err := e.enqueueAt(ctx, tx, issue.Key, read, e.now().Add(testingHeadReadAfter)); err != nil {
			return err
		}
	}
	if fence := judged.wait; by == atTesterCompletion && fence != nil && fence.WaitsFor == waitsForFence && fence.Serial >= 1 {
		bound := record.TestingFenceBound{Task: s.walk.Task, Entry: row.Entry, Record: row.HandoffRecord, Serial: fence.Serial, Tested: head,
			CompletedAt: row.CompletedAt.Truncate(time.Microsecond)}
		if err := e.enqueueAt(ctx, tx, issue.Key, bound, e.now().Add(testingFenceWait)); err != nil {
			return err
		}
	}
	if judged.wait != nil {
		return e.testingWaits(ctx, tx, issue, row, by, *judged.wait)
	}
	if place := s.walk.joinedPlace(claim.RoleTester); place > 0 && s.walk.joins() {
		returnTo := 0
		if judged.back != nil {
			returnTo = e.namedReturn(ctx, s, row).Position
		}
		return e.reportJoined(ctx, tx, s, place, returnTo, pr)
	}
	if s, err = e.testerAttestations(ctx, tx, s, row, judged.back != nil); err != nil {
		return err
	}
	if judged.back != nil {
		return e.transition(ctx, tx, s, TriggerTesterFailed, e.namedReturn(ctx, s, row), row, pr, moveWhy{Testing: judged.back})
	}
	if err := e.transition(ctx, tx, s, TriggerTesterPassed, record.TaskPlace{}, row, pr, moveWhy{}); err != nil || row.ReturnTo <= 0 {
		return err
	}
	// The line that the step named is not used is the pass's move's: it is written once the task
	// stands out of testing in this transaction, so a pass that moves nothing (a lingering tree, or
	// a line with no testing row) writes none, and a later state event that decides the same pass
	// writes it only with the move it makes. No state event decides a move once the task has left
	// testing (checkState), so the line is written once.
	moved, err := e.scopeAgain(ctx, tx, s)
	if err != nil {
		return err
	}
	if moved.at() != phase.Testing {
		e.logOnCommit(ctx, "workflow: the testing step passed, so the step the tester's completion named is not used",
			"issue", issue.Key, "head", head, "returnTo", row.ReturnTo)
	}
	return nil
}

// verdictMove moves s's task out of testing by the verdict of row, a tester's completion whose
// test record carries no check states serial, so no state of its head decides it (decideTesting).
// It is the move a tester made before the states decided any: a pass goes on to the task's next
// step, and a fail returns the work to the step the completion named (row.ReturnTo), or, where it
// named none, to the first implementation step before the tester (transition's returnOf). At a
// join the decision is the tester's report of its step instead (reportJoined), as a judged
// completion's is. The tester's input attestations are written here, from the verdict
// (testerAttestations), at a join too, before its report, since the join's settlement writes none
// for such a tester (settleJoin). Only the completion decides: by names it, and every other fact
// leaves the row alone, since nothing of this row is still owed. A row with no verdict either,
// which the route refuses, moves nothing and warns once.
func (e *Engine) verdictMove(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, by testingCause) error {
	if by != atTesterCompletion {
		return nil
	}
	fails := row.Verdict == "fail"
	if !fails && row.Verdict != "pass" {
		e.warnOnCommit(ctx, "workflow: the testing move has neither a check states serial nor a verdict; the completion route refuses such a completion",
			"issue", s.issue.Key)
		return nil
	}
	s, err := e.testerAttestations(ctx, tx, s, row, fails)
	if err != nil {
		return err
	}
	if place := s.walk.joinedPlace(claim.RoleTester); place > 0 && s.walk.joins() {
		returnTo := 0
		if fails {
			returnTo = e.namedReturn(ctx, s, row).Position
		}
		return e.reportJoined(ctx, tx, s, place, returnTo, pr)
	}
	if fails {
		return e.transition(ctx, tx, s, TriggerTesterFailed, e.namedReturn(ctx, s, row), row, pr, moveWhy{})
	}
	return e.transition(ctx, tx, s, TriggerTesterPassed, record.TaskPlace{}, row, pr, moveWhy{})
}

// testedJudgement is what the states the daemon holds at the tested head decide of a tester's
// completion (judgeTested): a wait (wait), a move back naming each check that does not pass
// (back), or, with neither, a pass. owesRead says the pull request stands at another head that no
// read answered after the completion (formerHead), so the move owes a read of it.
type testedJudgement struct {
	wait     *testingMove
	back     *testingMove
	owesRead bool
}

// judgeTested judges row, a tester's completion of issue naming its tested head and its test
// record's serial, on the states held at that head and pr, the pull request of its task, as
// decideTesting's comment says, and writes nothing. decideTesting acts on the judgement, and a
// join judges its tester's step by it when the join settles (settleJoin), so the step moves on
// the one rule wherever it stands. A row that names no head or no serial waits for the fence.
//
// The checks a CI job runs are left out where the engine leaves them (Config.TestingLeavesCI) and
// in a run that takes a fix (record.Store.RunFixesCI), whose fix rule takes such a failure and
// whose hold at the task's end waits for such a check to pass (retroHold). A run that takes no fix
// reads every check, the ones a CI job runs among them, since leaving those out would end its task
// with no step that read them.
func (e *Engine) judgeTested(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.PhaseRow, pr *record.PullRequest) (testedJudgement, error) {
	repo, head := testedHead(issue, row, pr)
	if head == "" || row.StatesSerial == nil {
		return testedJudgement{wait: &testingMove{Head: head, WaitsFor: waitsForFence}}, nil
	}
	fixesCI, err := e.store.RunFixesCI(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return testedJudgement{}, err
	}
	leaveCI := e.cfg.TestingLeavesCI || fixesCI
	serial := *row.StatesSerial
	former, observed := formerHead(pr, row, head)
	judged := testedJudgement{owesRead: former != "" && !observed && !leaveCI}
	reached, err := e.store.StatesFenceReached(ctx, tx, issue.Key, serial)
	if err != nil {
		return testedJudgement{}, err
	}
	if !reached {
		judged.wait = &testingMove{Head: head, WaitsFor: waitsForFence, Serial: serial}
		return judged, nil
	}
	// Dispatch keys each state by the configured rename's new name, lower-cased, and lower-cases a
	// name no rename moves as well. The move reads that key alone, so a state set under an old name
	// is never a fallback, and the recorded repository stays as the record spells it.
	held, err := e.store.HeadStates(ctx, tx, issue.Key, e.cfg.RepositoryRenames.CanonicalKey(repo), head)
	if err != nil {
		return testedJudgement{}, err
	}
	movedTo := ""
	if observed {
		movedTo = former
	}
	judgement, ok := judgeStates(held, leaveCI, movedTo)
	switch {
	case !ok:
		judged.wait = &testingMove{Head: head, WaitsFor: waitsForSet, PullRequestHead: offHead(head, pr)}
	case len(judgement.Waiting) > 0:
		judged.wait = &testingMove{Head: head, WaitsFor: waitsForChecks, Waiting: judgement.Waiting}
		if judged.owesRead {
			if atFormer, _ := judgeStates(held, leaveCI, former); len(atFormer.Waiting) == 0 {
				judged.wait.WaitsFor, judged.wait.Recorded = waitsForHead, former
			}
		}
	case len(judgement.Failing) > 0:
		judged.back = &testingMove{Head: head, Failing: judgement.Failing}
	}
	return judged, nil
}

// What a testing move that waits waits for, as the tester's notice names it (record.Notice's
// WaitsFor).
const (
	// waitsForFence is Dispatch's events through the serial of the tester's test record, some of
	// which the daemon does not hold yet.
	waitsForFence = "fence"
	// waitsForSet is the head's set of checks, which the daemon does not hold.
	waitsForSet = "set"
	// waitsForChecks is the states of the checks the judgement waits for.
	waitsForChecks = "checks"
	// waitsForHead is a GitHub read of the pull request answered after the tester's completion,
	// which says whether it left the tested head for the head the record holds (formerHead): each
	// check the move waits for is a CI check that such a read would fail.
	waitsForHead = "head"
	// waitsForHeadUnread is waitsForHead once the read the move owed ended at its bound with no
	// read GitHub answered (testingHeadUnread): the move holds the task in testing.
	waitsForHeadUnread = "head-unread"
	// waitsForFenceUnmet is waitsForFence once its bound passed with the states through the serial
	// still not held (testingFenceUnmet): the move holds the task in testing until they arrive.
	waitsForFenceUnmet = "fence-unmet"
)

// testingMove is one wait or one move back of the testing move at the tested head Head
// (decideTesting): a wait names what it waits for (WaitsFor), the fence's serial (Serial), the
// checks whose states it waits for (Waiting), for a wait for the head the head the record holds
// (Recorded), and for a fence whose bound passed the test record that named the serial (Record); a
// move back has no WaitsFor, and names each check that does not pass
// (Failing). A wait for the set of a head that no open pull request heads names the head the pull
// request stands at instead (PullRequestHead), since no state will come there. Its sentence is the
// words of the task of the step the work goes back to and of the architect's notice, and its
// notice carries the sentence and these values, so the words and the fields are one value.
type testingMove struct {
	Head            string
	WaitsFor        string
	Serial          int64
	Waiting         []string
	Recorded        string
	Record          string
	Failing         []record.FailingCheck
	PullRequestHead string
}

// offHead is the head the open pull request pr stands at where the tested head is another commit,
// "" where pr is no open pull request or heads the tested head: a set of check states at a commit
// that heads no pull request never comes, which the testing move's wait then says (offHeadWaitReason).
func offHead(tested string, pr *record.PullRequest) string {
	if _, head := taskHead(pr); head != tested {
		return head
	}
	return ""
}

// sentence is the move in words, written from its fields alone.
func (m testingMove) sentence() string {
	switch m.WaitsFor {
	case waitsForFence:
		return fmt.Sprintf("the move waits for Dispatch's check states through serial %d at %s", m.Serial, m.Head)
	case waitsForSet:
		if m.PullRequestHead != "" {
			return offHeadWaitReason(m.Head, m.PullRequestHead)
		}
		return "the move waits for Dispatch's states at " + m.Head
	case waitsForChecks:
		return "the move waits for the states of " + strings.Join(m.Waiting, ", ") + " at " + m.Head
	case waitsForHead:
		return "the move waits for a read of the pull request after the tester's completion: the tester tested " + m.Head +
			", the record holds " + m.Recorded + ", and " + strings.Join(m.Waiting, ", ") + " have not ended at " + m.Head
	case waitsForHeadUnread:
		return "the move could not read the pull request after the tester's completion, so it holds the task: the tester tested " + m.Head +
			", the record holds " + m.Recorded + ", and " + strings.Join(m.Waiting, ", ") + " have not ended at " + m.Head
	case waitsForFenceUnmet:
		return fmt.Sprintf("the move holds the task in testing: test record %s names check states serial %d, and after %s the daemon still holds "+
			"no state event of the issue through it, so nothing has decided the tester's step at %s; an event that reaches serial %d decides it then",
			m.Record, m.Serial, testingFenceWait, m.Head, m.Serial)
	}
	named := make([]string, len(m.Failing))
	for i, check := range m.Failing {
		named[i] = check.String()
	}
	return "these checks do not pass at " + m.Head + ": " + strings.Join(named, "; ")
}

// notice is the tester's phase-finished notice of the move, row being the tester's completion:
// the tester's summary, the move's sentence as its reason, and the move's head, wait and checks as
// its fields.
func (m testingMove) notice(row record.PhaseRow) record.Notice {
	return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: row.Summary,
		Reason: m.sentence(), Head: m.Head, WaitsFor: m.WaitsFor, Waiting: m.Waiting, Failing: m.Failing}
}

// namedReturn is the place of the step the tester's completion, row, named for s's task to return
// to (row.ReturnTo), which a fail returns the work to, and the zero place
// where it named none, which leaves the walk's default (transition's returnOf). The completion's
// step was judged against the task's steps where the task stands when it was taken
// (returnToOf), and is judged again here on s's walk, where the task stands in testing still.
// Should a later version of the plan have changed those steps while the move waited, a step they
// no longer take is logged and left, and the default holds.
func (e *Engine) namedReturn(ctx context.Context, s TaskScope, row record.PhaseRow) record.TaskPlace {
	if row.ReturnTo <= 0 {
		return record.TaskPlace{}
	}
	target, refusal := returnStep(s.issue, s.walk, standingIn(s.at()), row.ReturnTo, completionReport)
	if refusal != nil {
		e.logOnCommit(ctx, "workflow: the step the tester's completion named is no step its task can go back to now, so the walk's default takes the fail",
			"issue", s.issue.Key, "returnTo", row.ReturnTo, "why", refusal.cause)
		return record.TaskPlace{}
	}
	return target
}

// testingWaits is the testing move holding issue in testing for wait, decided by by. At the
// tester's completion it tells the architect, in wait's phase-finished notice of the tester's,
// and logs the wait from the same move (logTestingMove). At the end of the read the move owed with
// no read (atHeadUnread) it does the same for a wait for the head alone, told as
// waitsForHeadUnread, since the architect was told the move waits for a read that is not coming.
// At the bound of the wait for the fence (atFenceBound) it does the same for that wait, told as
// waitsForFenceUnmet with the test record that named the serial. At any other decision, and for any
// other wait at either end, it does neither, since the architect was told.
func (e *Engine) testingWaits(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.PhaseRow, by testingCause, wait testingMove) error {
	switch {
	case by == atTesterCompletion:
	case by == atHeadUnread && wait.WaitsFor == waitsForHead:
		wait.WaitsFor = waitsForHeadUnread
	case by == atFenceBound && wait.WaitsFor == waitsForFence:
		wait.WaitsFor, wait.Record = waitsForFenceUnmet, row.HandoffRecord
	default:
		return nil
	}
	if err := e.notice(ctx, tx, issue.Key, wait.notice(row)); err != nil {
		return err
	}
	e.logTestingMove(ctx, issue.Key, "waits", wait.Head, &wait)
	return nil
}

// logTestingMove logs `workflow: the testing move decided` once the fact commits, from the move
// the agent's objects are written from: transition calls it for the tester's moves back and on
// (TriggerTesterFailed, TriggerTesterPassed) once the move's row is chosen, with the phase moved
// to, its head and why.Testing, before a hold of the parent's children or of its retro takes the
// start's place, so a held move logs it too; and testingWaits calls it, where it tells the
// architect of a wait, with waits, the wait's head and the move it gives notice. Its attributes
// are issue, head, leave_ci (the engine's TestingLeavesCI), move, and, only where m is set,
// waits_for, waiting and failing (the ids of m's failing checks), so a move with no testingMove
// logs no check and reads no field of a nil m. A task that stops at the fail, since no step
// before the tester can take the work,
// logs its stop instead (stopUnreturned). Beside this line decideTesting logs two of its own, each
// of the step the tester's completion named (row.ReturnTo): that a pass leaves it unused, and, in
// namedReturn, that a fail finds it no step the task can go back to now.
func (e *Engine) logTestingMove(ctx context.Context, issue, move, head string, m *testingMove) {
	args := []any{"issue", issue, "head", head, "leave_ci", e.cfg.TestingLeavesCI, "move", move}
	if m != nil {
		failing := make([]string, 0, len(m.Failing))
		for _, check := range m.Failing {
			failing = append(failing, check.Check)
		}
		args = append(args, "waits_for", m.WaitsFor, "waiting", m.Waiting, "failing", failing)
	}
	e.logOnCommit(ctx, "workflow: the testing move decided", args...)
}

// checkState holds one of Dispatch's check.state_changed events of an issue, recorded or not, in
// the fact's own transaction, so the state, the head's set and the serial commit together with
// the event's record as processed, and never apart from it. A readable event holds the head's set
// (record.Store.PutCheckSet) and any check state it names (PutCheckState), each behind the guard
// that a lower Dispatch sequence changes nothing. An event that tells no set (a nil Checks) keeps
// the set held, so a head no event told a set of keeps the testing move waiting for it rather than
// passing as a head with no check. An unreadable fact holds only its serial.
// Both serials count toward the testing move's fence (PutCheckStateSerial). The handler logs a
// changed set or state, or warns that it held only the serial and why. An event of an issue the
// workflow does not record yet is held the same way and decides nothing, since no move of it
// stands: the three tables key by the issue alone, so the states the issue is recorded with are
// the ones its first testing move reads.
//
// So each issue of the project costs rows whether or not the workflow ever records it. It holds
// one check_state_sets row for each repository and head a set was told at. It holds one
// check_states row for each repository, head and check a state was told of. It holds one
// check_state_serials row for each serial of its log. The boot's catch-up writes it one
// check_state_cursors row, its cursor while it has no record. Nothing prunes any of these rows.
//
// A newer state of a check a CI job runs that says its job ended at the head without a pass
// (ciJobFailed), where the state the daemon held there before said no such failure, is told to the
// implementer at once, in the same transaction (tellCIFailure): the failure does not wait for the
// tester's or the reviewer's step to end, and it moves nothing. The boot's catch-up of check states
// (CatchingUpStates) is told nothing here, since a later event of the same catch-up can replace
// the failure; it tells each failure that stands once its events are applied
// (TellStandingCIFailures).
//
// What the daemon holds at the head is read before the writes, and each write's answer is kept, so
// an accepted change (acceptedChange of the check's state, acceptedSetChange of the head's set)
// gives each current reader of a task that takes a fix one prompt to read Dispatch again
// (promptReaders). A higher sequence with the same content changes nothing, and a lower one the
// store refused tells nothing.
//
// After the tester has completed, the event decides the testing move again (redecideTesting),
// whether or not it names a head: its serial can still be the one the fence waits for. A
// changed pull request head also decides the move again, and so does a GitHub read of the pull
// request at the head the record holds, since either can say whether the pull request left the
// tested head (formerHead). Before the tester completes, or outside
// testing, the event is held and moves nothing. Where the read before the transaction (ReadFact)
// found the move other than the transaction finds it able to decide, the transaction holds
// nothing, ends nothing and is applied again on a new read (staleTestingRead).
// applyAndFix still applies the fix rule after the handler, so a new CI state can start a fix
// beside another step.
func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.staleTestingRead(ctx, tx, fact.Key); err != nil {
		return intake.Result{}, err
	}
	if fact.Unreadable == "" {
		held, err := e.store.HeadStates(ctx, tx, fact.Key, fact.Repo, fact.Head)
		if err != nil {
			return intake.Result{}, err
		}
		setWritten, err := e.store.PutCheckSet(ctx, tx, fact.Key, fact.Repo, fact.Head, fact.Checks, fact.Mark.Seq)
		if err != nil {
			return intake.Result{}, err
		}
		stateWritten := false
		var changed []record.CIStateSnapshot
		if fact.Check != "" {
			before, wasHeld := held.States[fact.Check]
			state := record.HeldCheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
				State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq}
			newer, err := e.store.PutCheckState(ctx, tx, state)
			if err != nil {
				return intake.Result{}, err
			}
			stateWritten = newer
			if ciJobFailed(fact.State, fact.CICase) && newer && !(wasHeld && sameFailure(before, state)) && !catchingUp(ctx) {
				if err := e.tellCIFailure(ctx, tx, *issue, state); err != nil {
					return intake.Result{}, err
				}
			}
			if acceptedChange(newer, wasHeld, before, state) {
				changed = append(changed, snapshotOf(state))
			}
		}
		var set *[]string
		if acceptedSetChange(setWritten, held.Checks, fact.Checks) {
			checks := append([]string{}, fact.Checks...)
			set = &checks
		}
		if err := e.promptReaders(ctx, tx, *issue, fact, changed, set); err != nil {
			return intake.Result{}, err
		}
		if setWritten || stateWritten {
			e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
				"state", fact.State, "reason", fact.Reason)
		}
	}
	if err := e.store.PutCheckStateSerial(ctx, tx, fact.Key, fact.Serial); err != nil {
		return intake.Result{}, err
	}
	if fact.Unreadable != "" {
		e.warnOnCommit(ctx, "workflow: only the serial of an unreadable check state event is held", "issue", fact.Key, "serial", fact.Serial, "reason", fact.Unreadable)
	}
	if issue == nil {
		return intake.Result{}, nil
	}
	return intake.Result{}, e.redecideTesting(ctx, tx, *issue)
}

// redecideTesting decides again, after one of issue's check state events, the move of each task
// of issue's run that stands in testing with its tester's completion standing (redecideTestingOn),
// in task id order (scopes). It tells the architect of no other wait. A move of one task writes
// the issue the next task's copy was read from, so each task after the first decided is read again
// (scopeAgain).
func (e *Engine) redecideTesting(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	decided := false
	for _, s := range scopes {
		if decided {
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return err
			}
		}
		if s.at() != phase.Testing {
			continue
		}
		if err := e.redecideTestingOn(ctx, tx, s, nil, atStateEvent); err != nil {
			return err
		}
		decided = true
	}
	return nil
}

// redecideTestingOn decides the move of s's task again where it stands in testing and its tester
// has completed (decideTesting, on the tester's row of the step the task stands at, decided by
// by), on the task's own pull request alone (scopePullRequestRow). After a check state event pr is
// nil, and the move reads that pull request. After a pull request event or a read of it, pr is the
// pull request as that fact just recorded it; a fact of any other pull request moves nothing. A
// task with no pull request of its own moves nothing on another pull request's fact. It tells the
// architect of no other wait.
func (e *Engine) redecideTestingOn(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, by testingCause) error {
	if s.at() != phase.Testing {
		return nil
	}
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
	if err != nil || !row.Completed() {
		return err
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	switch {
	case pr == nil:
		pr = own
	case own == nil || !e.samePullRequest(*own, *pr):
		return nil
	}
	return e.decideTesting(ctx, tx, s, row, pr, by)
}

// testingHeadUnread decides the testing move again once the read of the pull request it owed
// (record.TestingHeadRead) ended at its bound with no read GitHub answered
// (intake.TestingHeadUnread). It acts only while the issue of the fact's pull request stands in
// testing and its tester's row is still the completion the read was written for, of the same
// entry and completed at the same time: the bound of a read an earlier completion owed moves
// nothing. The move then decides on what the record holds. Where it still waits for the head, the
// task stays in testing and the architect is told once (testingWaits, waitsForHeadUnread); a read
// made later still decides, as any read of the pull request does (mergeability).
func (e *Engine) testingHeadUnread(ctx context.Context, tx pgx.Tx, fact intake.TestingHeadUnread) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.Issue != fact.Issue {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok || s.at() != phase.Testing {
		return intake.Result{}, err
	}
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
	if err != nil || !row.Completed() || row.Entry != fact.Entry || !row.CompletedAt.Equal(fact.CompletedAt) {
		return intake.Result{}, err
	}
	return intake.Result{}, e.decideTesting(ctx, tx, s, row, pr, atHeadUnread)
}

// testingFenceUnmet tells the architect that the check states through the serial of the tester's
// test record have not arrived within testingFenceWait, once the bound the completion wrote comes
// due (record.TestingFenceBound, intake.TestingFenceUnmet). It acts only while the fact's task
// stands in testing, its tester's row is still the completion the bound was written for (the same
// entry, completion time, test record and serial), and the daemon still holds no state event of the
// issue through that serial (record.Store.StatesFenceReached): a bound whose states came, which
// have decided the move or are what it waits on, or one of an earlier completion, does nothing. It
// moves nothing and reads nothing of Dispatch: the task stays in testing, the architect is told once
// in the tester's phase-finished notice (testingWaits, waitsForFenceUnmet), and an event that
// reaches the serial later decides the move as it would have (checkState).
func (e *Engine) testingFenceUnmet(ctx context.Context, tx pgx.Tx, fact intake.TestingFenceUnmet) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	scopes, err := e.scopes(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	at := slices.IndexFunc(scopes, func(s TaskScope) bool { return s.walk.Task == fact.Task && s.at() == phase.Testing })
	if at < 0 {
		return intake.Result{}, nil
	}
	s := scopes[at]
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
	if err != nil || !row.Completed() || row.Entry != fact.Entry || !row.CompletedAt.Equal(fact.CompletedAt) || row.HandoffRecord != fact.Record ||
		row.StatesSerial == nil || *row.StatesSerial != fact.Serial {
		return intake.Result{}, err
	}
	reached, err := e.store.StatesFenceReached(ctx, tx, issue.Key, fact.Serial)
	if err != nil || reached {
		return intake.Result{}, err
	}
	return intake.Result{}, e.testingWaits(ctx, tx, *issue, row, atFenceBound, testingMove{Head: fact.Tested, WaitsFor: waitsForFence, Serial: fact.Serial})
}

// ciJobFailed says whether a state of a check is one of a check a CI job runs whose job ended at
// its head without a pass: the state names a CI case that is an end, the case is not a success,
// and the state is not yes. A cancelled or skipped job ended without a pass too.
func ciJobFailed(state, ciCase string) bool {
	return cicase.Ended(ciCase) && ciCase != "success" && state != stateYes
}

// sameFailure says whether two states of one check at one head say the same failure: the same
// answer, the same reason and the same case of its job, whatever roles the results came from.
func sameFailure(a, b record.HeldCheckState) bool {
	return a.State == b.State && a.Reason == b.Reason && a.CICase == b.CICase
}

// catchingUpStates is the key of the mark CatchingUpStates puts on a context.
type catchingUpStates struct{}

// CatchingUpStates is ctx marked as the boot's catch-up of check states (internal/daemon's
// catchUpIssueStates). checkState holds each state event applied under it as it holds a live
// one, and tells the implementer no failure: a later event of the same catch-up can replace the
// failure, and nothing would withdraw the message. The catch-up tells each failure that stands
// once it has applied its events (TellStandingCIFailures).
func CatchingUpStates(ctx context.Context) context.Context {
	return context.WithValue(ctx, catchingUpStates{}, true)
}

// catchingUp says whether ctx is the boot's catch-up of check states (CatchingUpStates).
func catchingUp(ctx context.Context) bool {
	marked, _ := ctx.Value(catchingUpStates{}).(bool)
	return marked
}

// StatesAt is what the daemon holds of an issue's checks at one head of one repository, by check
// id (record.HeadStates.States).
type StatesAt struct {
	Repo, Head string
	States     map[string]record.HeldCheckState
}

// TellStandingCIFailures tells the implementer of issue key each failure the boot's catch-up of
// check states left standing (tellCIFailure), once the catch-up has applied its events. before is
// what the daemon held at each head the catch-up's events name, read before it applied the first
// of them. A check is told where its state now says that its CI job ended at the head without a
// pass (ciJobFailed) and before held no state of it, or a state that said no such failure
// (sameFailure): the rule checkState gives a live event, taken from the state before the catch-up
// to the state after it. So a failure that a later event of the same catch-up replaced tells
// nobody, and neither does a failure the daemon held before the catch-up, which was told when it
// was held. The checks of each head are told in the order of their ids.
func (e *Engine) TellStandingCIFailures(ctx context.Context, tx pgx.Tx, key string, before []StatesAt) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	for _, at := range before {
		held, err := e.store.HeadStates(ctx, tx, key, at.Repo, at.Head)
		if err != nil {
			return err
		}
		for _, check := range slices.Sorted(maps.Keys(held.States)) {
			state := held.States[check]
			prior, wasHeld := at.States[check]
			if !ciJobFailed(state.State, state.CICase) || (wasHeld && sameFailure(prior, state)) {
				continue
			}
			if err := e.tellCIFailure(ctx, tx, *issue, state); err != nil {
				return err
			}
		}
	}
	return nil
}

// tellCIFailure tells the implementer of issue that state, a check a CI job runs, fails at its
// head: one message on the implementer's role topic (ciFailureMessage) naming the pull request,
// the check, the head, the job's case and the state, written in the transaction of the state event
// or of the catch-up that holds it, and once it is queued the line `workflow: the implementer is
// told of a failed CI job`, written from that row. The implementer reads the job's log and decides
// whose failure it is. Only a state at the head of the open pull request on record of the issue's
// own branch (the own pull request of its task that merges, record.Store.MergePullRequestRow), in
// its repository, is told: a head the pull request has left is no head the implementer works on. It
// tells no other role, starts no implementer and moves nothing, so the tester or the reviewer that
// works goes on. A task whose run takes a fix (record.PlanTask.FixesCI) is told nothing here: the
// fix rule (fixRule) gives the failure to the step that holds it, or starts the fix, so the
// implementer hears it once.
//
// It tells nobody where tellChecks tells the implementer nothing. In merging, a held issue
// standing there among them (record.StandsIn), the merge and what breaks it are the merger's to
// decide, and the merger asks the implementer when it needs it. A parent waiting in
// awaiting_children has no role working it, and its next testing round runs the checks again.
// Linger holds a member of a closed tree where it stood (record.TreeLingers), so nobody is told
// there either.
func (e *Engine) tellCIFailure(ctx context.Context, tx pgx.Tx, issue record.Issue, state record.HeldCheckState) error {
	if issue.Phase == phase.AwaitingChildren || record.StandsIn(issue, phase.Merging) {
		return nil
	}
	if fixesCI, err := e.store.RunFixesCI(ctx, tx, issue.Key, issue.Generation); err != nil || fixesCI {
		return err
	}
	pr, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil || pr == nil {
		return err
	}
	if pr.State != record.PullRequestOpen || pr.Repo != state.Repo || pr.HeadSHA != state.Head {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: issue.Key, role: claim.RoleImplementer, row: issue.Key}}, nil, nil)
	if err != nil {
		return err
	}
	for _, to := range addressed {
		row := ciFailureMessage(string(to.token), pr.Number, state)
		if err := e.enqueue(ctx, tx, to.issue, row); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the implementer is told of a failed CI job", "issue", issue.Key, "pull_request", row.PullRequest,
			"check", row.Check, "repo", state.Repo, "head", row.Head, "ci_case", row.CICase)
	}
	return nil
}

// ciFailureMessage is the implementer's message that state fails at the head of pull request
// number, sent to the role holder token: its fields are the pull request, the state's head, check
// and job's case, and its body is written from those fields and the state's answer (its state, and
// its reason where it has one). The check's id and the state's reason are Dispatch's text, and the
// body is read into the implementer's prompt, so each is quoted as a Go string (strconv.Quote), as
// tellChecks quotes a check's name: the quotes bound it, and a quote or a newline inside it is
// escaped.
func ciFailureMessage(token string, number int, state record.HeldCheckState) record.RoleMessage {
	message := record.RoleMessage{Role: token, PullRequest: number, Head: state.Head, Check: state.Check, CICase: state.CICase}
	answer := state.State
	if state.Reason != "" {
		answer += " (" + strconv.Quote(state.Reason) + ")"
	}
	message.Body = fmt.Sprintf("Pull request #%d: check %s fails at %s, where its CI job ended %s; its state there is %s. Nothing moved on it: read the job's log and decide whose failure it is.",
		message.PullRequest, strconv.Quote(message.Check), message.Head, message.CICase, answer)
	return message
}

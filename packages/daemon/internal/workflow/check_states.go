package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
// checks that no CI job runs. The move passes it for a run that takes a fix alone
// (record.Store.RunFixesCI, decideTesting): a run that takes none has no fix to answer such a
// failure and no hold at its end to catch it, so it reads every check, the ones a CI job runs
// among them.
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
// A fail or a pass and a fail is a fail whatever its CI run says.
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

// testedHead is where the testing move reads the states: the commit the tester's completion
// reported, the head its test record names, in the repository of the pull request on record. The
// record is the one witness of the head the tester tested: the pull request's head can have moved
// while the tester worked (a merge forward asked of the implementer while the issue stays in
// testing, say), so the move never substitutes that head for the one the tester recorded. The
// route refuses a tester's completion of testing that names no commit. The repository is the
// recorded identity, spelled as the record spells it: decideTesting reads the states under its
// key (ghrepo.Renames.CanonicalKey).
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
// event decides the move (checkState) and nothing more of the tester is owed. Every completion the
// route takes in testing names its head and its record's serial, so an empty head or no serial
// here means no completion the states decide stands, and the tester still works the phase. This
// is the rule for both readers of a tester's claim that ended: the failure that holds nothing
// (claimFailed's holdsNothingFor) and the report of the claims nothing will wake (Stranded). The
// row read is the tester's row of the step at place of task (record.StepRowOf), and the tester's
// row now (record.PhaseRowOf) for a run with no plan rows, which names task "". It reads the
// rows only where role is the tester and at is testing, so a reader that asks it of many claims
// reads them for those alone.
func completedTestAt(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, at phase.Phase, task string, place int, role claim.Role) (string, error) {
	if role != claim.RoleTester || at != phase.Testing {
		return "", nil
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	row := record.PhaseRowOf(rows, claim.RoleTester)
	if task != "" {
		row, _ = record.StepRowOf(rows, claim.RoleTester, task, place)
	}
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

// decideTesting moves s's task out of testing by the states the daemon holds of its issue's
// checks at the tested head, the tester's completion row being row, the tester's row of the step
// the task stands at, and pr the pull request of the task. Nothing of Dispatch is read here: the
// states arrive as check.state_changed events (checkState), the serial of the tester's test record
// came with its completion (api's handoffRecord), and a read of the issue's event log the move
// needs is the daemon's, asked for once the completion commits (askFirstStates).
//
// The route refuses a completion of testing that names no head, and one whose test record carries
// no check states serial (api's handoffRecord, CHECK_STATES_SERIAL_REQUIRED). If such a row
// reaches the move, it reads no state, moves nothing and sends no notice; the completion's
// committed fact warns once. With a tested head and a serial the move waits until the daemon
// holds every state event of the issue from serial 1 through the record's
// (record.Store.StatesFenceReached), since each event the tester's results caused has a serial at
// or below it: below that fence the states held may be the ones from before those results, or
// lack a state an earlier event set and no later one replaced. A wait at the tester's completion
// where the daemon holds no serial 1 asks for a read of the issue's event log (askFirstStates). At
// the fence it decides only once every check it reads holds a conclusive state there
// (judgeStates: the checks that no CI job runs in a run that takes a fix
// (record.Store.RunFixesCI), and every check, those a CI job runs among them, in a run that
// takes none): a head with no set held, or a check the judgement waits for, a check with no
// state among them, moves nothing, whatever the other checks read, since a later state of the
// waiting check changes what the task must name. The move reads only the tested head, even when
// the pull request records a different head; a CI check that would otherwise wait there does not
// pass and names the new head. Then every check it reads passing moves the task on to its next
// step, and the step the completion named for its task to return to (row.ReturnTo) is not used,
// which the log says once, when the pass moves the task out of testing. Otherwise the work goes
// back, the task naming each check it reads that does not pass with its state and its reason: to
// the step the completion named (namedReturn), or, where it named none, by the walk's default,
// the first implementation step before the tester (transition's returnOf), implementing for a run
// with no plan rows. Each wait and each move back is one testingMove, which writes the words of
// the task of the step the work goes back to and the architect's notice and the notice's fields
// from the same values. atCompletion is whether the tester's completion is the fact deciding:
// only that one tells the architect of a wait, in one phase-finished notice that names what the
// move waits for, so each later check state or pull request head change that leaves the move
// waiting tells nothing more.
func (e *Engine) decideTesting(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, atCompletion bool) error {
	issue := s.issue
	repo, head := testedHead(issue, row, pr)
	if head == "" {
		if atCompletion {
			e.warnOnCommit(ctx, "workflow: the testing move has no tested head; the completion route refuses such a completion", "issue", issue.Key)
		}
		return nil
	}
	if row.StatesSerial == nil {
		if atCompletion {
			e.warnOnCommit(ctx, "workflow: the testing move has no check states serial; the completion route refuses such a completion", "issue", issue.Key)
		}
		return nil
	}
	serial := *row.StatesSerial
	reached, err := e.store.StatesFenceReached(ctx, tx, issue.Key, serial)
	if err != nil {
		return err
	}
	if !reached {
		if atCompletion {
			if err := e.askFirstStates(ctx, tx, issue.Key); err != nil {
				return err
			}
		}
		return e.testingWaits(ctx, tx, issue, row, atCompletion, testingMove{Head: head, WaitsFor: waitsForFence, Serial: serial})
	}
	// Dispatch keys each state by the configured rename's new name, lower-cased, and lower-cases a
	// name no rename moves as well. The move reads that key alone, so a state set under an old name
	// is never a fallback, and the recorded repository stays as the record spells it.
	held, err := e.store.HeadStates(ctx, tx, issue.Key, e.cfg.RepositoryRenames.CanonicalKey(repo), head)
	if err != nil {
		return err
	}
	// A run that takes no fix reads every check, the ones a CI job runs among them: nothing opens a
	// fix for a CI failure of such a run and no hold at its end waits for the check to pass
	// (retroHold), so leaving those checks out would end its task with no step that read them.
	fixesCI, err := e.store.RunFixesCI(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	var movedTo string
	if pr != nil && pr.HeadSHA != "" && pr.HeadSHA != head {
		movedTo = pr.HeadSHA
	}
	judgement, judged := judgeStates(held, fixesCI, movedTo)
	switch {
	case !judged:
		return e.testingWaits(ctx, tx, issue, row, atCompletion, testingMove{Head: head, WaitsFor: waitsForSet, PullRequestHead: offHead(head, pr)})
	case len(judgement.Waiting) > 0:
		return e.testingWaits(ctx, tx, issue, row, atCompletion, testingMove{Head: head, WaitsFor: waitsForChecks, Waiting: judgement.Waiting})
	case len(judgement.Failing) > 0:
		move := testingMove{Head: head, Failing: judgement.Failing}
		return e.transition(ctx, tx, s, TriggerTesterFailed, e.namedReturn(ctx, s, row), row, pr, moveWhy{Testing: &move})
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
	if moved.issue.Phase != phase.Testing {
		e.logOnCommit(ctx, "workflow: the testing step passed, so the step the tester's completion named is not used",
			"issue", issue.Key, "head", head, "returnTo", row.ReturnTo)
	}
	return nil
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
)

// testingMove is one wait or one move back of the testing move at the tested head Head
// (decideTesting): a wait names what it waits for (WaitsFor), the fence's serial (Serial) and the
// checks whose states it waits for (Waiting); a move back has no WaitsFor, and names each check
// that does not pass (Failing). A wait for the set of a head that no open pull request heads names
// the head the pull request stands at instead (PullRequestHead), since no state will come there.
// Its sentence is the words of the task of the step the work goes back to and of the architect's
// notice, and its notice carries the sentence and these values, so the words and the fields are
// one value.
type testingMove struct {
	Head            string
	WaitsFor        string
	Serial          int64
	Waiting         []string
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
// to (row.ReturnTo), which a fail of the check states returns the work to, and the zero place
// where it named none, which leaves the walk's default (transition's returnOf). The completion's
// step was judged against the task's steps where the task stands when it was taken
// (returnToOf), and is judged again here on s's walk, where the task stands in testing still.
// Should a later version of the plan have changed those steps while the move waited, a step they
// no longer take is logged and left, and the default holds.
func (e *Engine) namedReturn(ctx context.Context, s TaskScope, row record.PhaseRow) record.TaskPlace {
	if row.ReturnTo <= 0 {
		return record.TaskPlace{}
	}
	target, refusal := returnStep(s.issue, s.walk, standingIn(s.issue.Phase), row.ReturnTo)
	if refusal != nil {
		e.logOnCommit(ctx, "workflow: the step the tester's completion named is no step its task can go back to now, so the walk's default takes the fail",
			"issue", s.issue.Key, "returnTo", row.ReturnTo, "why", refusal.cause)
		return record.TaskPlace{}
	}
	return target
}

// testingWaits is the testing move holding issue in testing for wait. At the tester's completion
// it tells the architect, in wait's phase-finished notice of the tester's, and logs the wait from
// the same move (logTestingMove); at a later decision it does neither, since the architect was
// told.
func (e *Engine) testingWaits(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.PhaseRow, atCompletion bool, wait testingMove) error {
	if !atCompletion {
		return nil
	}
	if err := e.notice(ctx, tx, issue.Key, wait.notice(row)); err != nil {
		return err
	}
	e.logTestingMove(ctx, issue.Key, "waits", wait.Head, &wait)
	return nil
}

// askFirstStates asks the daemon, once the tester's completion commits, to read issue's Dispatch
// event log (Config.ReadCheckStates) where its testing move waits on the fence and the daemon holds
// no serial 1 of issue (the fence of serial 1, record.Store.StatesFenceReached). That is the shape
// an issue leaves whose first state events the live consumer took before the workflow recorded
// it, and held nowhere (checkState). Each event the read applies decides the move again
// (redecideTesting), so the move decides once the read holds every serial through the record's.
// Where serial 1 is held, the workflow recorded the issue before its first event, so the live
// consumer delivers each serial still missing as Dispatch publishes it, and the boot's catch-up
// one an outage kept from it: the move waits for their events and reads nothing. Only the
// completion asks: the decisions the read's events make ask nothing, so an event the read holds
// back, one whose state word this release does not know (intake.ErrUnknownCheckStateWord), sets
// off no second read and keeps the fence below it. The commit logs the ask.
func (e *Engine) askFirstStates(ctx context.Context, tx pgx.Tx, issue string) error {
	if e.cfg.ReadCheckStates == nil {
		return nil
	}
	first, err := e.store.StatesFenceReached(ctx, tx, issue, 1)
	if err != nil || first {
		return err
	}
	e.logOnCommit(ctx, "workflow: the testing move waits for state events of an issue whose serial 1 the daemon does not hold, so the daemon reads its event log", "issue", issue)
	store.OnCommit(ctx, func() { e.cfg.ReadCheckStates(issue) })
	return nil
}

// logTestingMove logs `workflow: the testing move decided` once the fact commits, from the move
// the agent's objects are written from: transition calls it for the tester's moves back and on
// (TriggerTesterFailed, TriggerTesterPassed) once the move's row is chosen, with the phase moved
// to, its head and why.Testing, before a hold of the parent's children or of its retro takes the
// start's place, so a held move logs it too; and testingWaits calls it, at the completion, with
// waits, the wait's head and the move it gives notice. Its attributes are issue, head, move,
// and, only where m is set, waits_for, waiting and failing (the ids of m's failing checks), so a
// move with no testingMove logs no check and reads no field of a nil m. A task that stops at the
// fail, since no step before the tester can take the work, logs its stop instead (stopUnreturned).
// Beside this line decideTesting logs two of its own, each of the step the tester's completion
// named (row.ReturnTo): that a pass leaves it unused, and, in namedReturn, that a fail finds it no
// step the task can go back to now.
func (e *Engine) logTestingMove(ctx context.Context, issue, move, head string, m *testingMove) {
	args := []any{"issue", issue, "head", head, "move", move}
	if m != nil {
		failing := make([]string, 0, len(m.Failing))
		for _, check := range m.Failing {
			failing = append(failing, check.Check)
		}
		args = append(args, "waits_for", m.WaitsFor, "waiting", m.Waiting, "failing", failing)
	}
	e.logOnCommit(ctx, "workflow: the testing move decided", args...)
}

// checkState holds one of Dispatch's check.state_changed events of an issue the workflow records,
// in the fact's own transaction, so the state, the head's set and the serial commit together with
// the event's record as processed, and never apart from it. A readable event holds the head's set
// (record.Store.PutCheckSet) and any check state it names (PutCheckState), each behind the guard
// that a lower Dispatch sequence changes nothing. An unreadable fact holds only its serial.
// Both serials count toward the testing move's fence (PutCheckStateSerial). The handler logs a
// changed set or state, or warns that it held only the serial and why. An event of an issue the
// workflow does not record is held nowhere; once the workflow records the issue, a read of its
// event log applies the event again (the boot's catch-up, or the one the testing move asks for
// where it holds no serial 1, askFirstStates).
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
// changed pull request head also decides the move again, since a wait for CI at a former head can
// no longer rely on Dispatch's CI reconcile pass. Before the tester completes, or outside
// testing, the event is held and this handler makes no testing move. applyAndFix still applies
// the fix rule after the handler, so a new CI state can start a fix beside another step.
func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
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
		if s.issue.Phase != phase.Testing {
			continue
		}
		if err := e.redecideTestingOn(ctx, tx, s, nil); err != nil {
			return err
		}
		decided = true
	}
	return nil
}

// redecideTestingOn decides the move of s's task again where it stands in testing and its tester
// has completed (decideTesting, on the tester's row of the step the task stands at), on the task's
// own pull request alone (scopePullRequestRow). After a check state event (redecideTesting) pr is
// nil, and the move reads that pull request. After a pull request event pr is the pull request as
// the event just recorded it, and the move decides on it, at the head the event recorded, only
// where it is the task's own (samePullRequest). An event of any other pull request moves nothing,
// and neither does one where the task has no pull request of its own: the facts of a linked pull
// request on a branch no task holds, and of one of another repository, are read on the scope of the
// task that merges (pullRequestScope), and neither is any task's own, so the repository and the
// head the move reads never come from one. It tells the architect of no other wait.
func (e *Engine) redecideTestingOn(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if s.issue.Phase != phase.Testing {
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
	return e.decideTesting(ctx, tx, s, row, pr, false)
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
// whose failure it is. Only a state at the head of the open pull request on record, in its
// repository, is told: a head the pull request has left is no head the implementer works on. It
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
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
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

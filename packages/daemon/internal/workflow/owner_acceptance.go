package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The owner's acceptance is the step `acceptance:owner`, the one step of the owner's that a plan
// this release takes holds, on the project's default steps and on each plan that names it: the
// issue's own architect (record.OwnerClaim) accepts the issue with sign_off or moves it back with
// request_backward_move, and no worker runs it. Its start tells that architect the step once, as
// the notice owner-step (tellOwnersAcceptance), beside the reviewer's phase-finished, and so does
// a parent's return from awaiting_children to its acceptance (ReturnFromChildren). The owner of
// the acceptance of a part is its task's sub-owner (record.OwnerClaim over the part's task), which
// the owner-step names (record.Notice.To) and each reader below reads for the task it acts for
// (acceptanceOwner); no plan with a part passes register_plan yet (plan.Supported). Two tasks can
// stand at their acceptances at once, a part's and one of the top level's, each its own owner's:
// each reader below that weighs one owner's claim, its ready, its fire, its silence or its
// failure, reads that owner's own acceptance (acceptanceOf), and each that tells every owner reads
// each in turn (ownedAcceptances).
//
// One notice can reach no turn: it can be dropped, refused at its publish, or delivered to an
// agent that died or lost its session before it read it, and the release of the owner's pod then
// leaves the acceptance waiting with nothing that will tell anyone. So the daemon tells the step
// again, with one owner-step, where no turn of the owner heard it, by these paths, each through
// one writer (tellOwedStep):
//
//   - at each ready of the owner's claim, to a session the told mark says was not told
//     (tellOwedAfterCatchUp, toldThisSession): an architect's after the catch-up at each ready of
//     its claim (claimReady), a sub-owner's at its ready, which has no catch-up, where a fresh
//     session, a launch that does not resume the session the last owner-step reached and the
//     launch that follows a failure of the claim are told, and an architect's after the catch-up
//     that no launch wrote, a hand-over of what the tree keeps among them (CatchUpTheTreesOwed);
//   - the periodic pass over an owner silent past the bound (ownerSilent), which the daemon's
//     silence sweep mints for an owner idle over the open run it keys that owner's fact on: for an
//     architect the newest open run of its issue whose task is no part, for a sub-owner the open
//     run of its own acceptance;
//   - the fire of the backstop that the release of the owner's pod arms at its acceptance
//     (ownerBackstopFired), which wakes the owner too, and the fire of the backstop that the first
//     wake tick after the boot arms for an owner the release before released with none (the
//     daemon's armMissedOwnerBackstops), which then acts as that backstop;
//   - and the boot's repair of an acceptance a release before left with no owner at work
//     (ownersAcceptanceRepair): run 2 of a run that release started under the architect above,
//     and an owner it left failed, which is started again.
//
// No path tells while an owner-step of the same run waits to go (owedOwnersStep), and a path that
// finds the owner's last report explaining its wait tells nothing until that report's bound has
// passed (ReportExplainsQuiet). The owner's silence runs from the latest of its last step, the
// run's start and the end of the run's last owner-step, told or not (OwnerSilentSince,
// record.IssueStepRun.NoticeEndedAt), so a notice that reached no turn opens a silence of its own.

// ownersAcceptance is the owner's acceptance issue stands in on w, the walk of its run: the step
// of accepting (standingStep), unheld, of an issue in the workflow. Every acceptance a plan this
// release takes holds is the owner's (plan.Supported refuses an acceptance with no key or another
// key), and a run with no plan rows walks the default steps, whose acceptance is the owner's too.
func ownersAcceptance(w Walk, issue record.Issue) (standing, bool) {
	if issue.Phase != phase.Accepting || issue.Hold != nil || !record.InWorkflow(issue) {
		return standing{}, false
	}
	step, ok := standingStep(w, issue)
	if !ok || step.at != phase.Accepting {
		return standing{}, false
	}
	return step, true
}

// acceptanceOwner is the owner of the acceptance s stands at, the owner of s's task by the one
// rule (record.OwnerClaim over s's plan and task), and the role its claim holds: the issue's own
// architect for a task of the top level and for a run with no plan rows, and for a part its task's
// sub-owner. It is the claim the start of the step names (startAgent) and the owner-step reaches
// (tellOwner), and each reader here that weighs a claim against the owner of an acceptance reads
// it for the scope it acts for (ownedAcceptancesOn).
func acceptanceOwner(s TaskScope) (claim.Token, claim.Role, error) {
	return record.OwnerClaim(s.issue, s.plan, s.Task())
}

// ownedAcceptance is one owner of an acceptance an issue stands in (ownedAcceptancesOn): the
// owner's claim, the role that claim holds, and the scope of the first task, in task id order,
// whose acceptance it owns.
type ownedAcceptance struct {
	owner claim.Token
	role  claim.Role
	scope TaskScope
}

// ownedAcceptancesOn is each owner of an acceptance issue stands in, on stored, the plan of its
// run, which the caller read. Two tasks can stand at their owner's acceptance at once, a part's and
// one of the top level among them, and each acceptance is its own task's owner's. The tasks are the
// ones a settlement wakes the owners of and the catch-up weighs (acceptingTasks: each task that
// stands at its owner's acceptance and is not held), read here off the plan: each task whose copy
// stands in accepting with no hold (scopesOn), in task id order. Each owner (acceptanceOwner) is
// named once, with the scope of its first such task, so a reader that weighs one owner reads that
// owner's own acceptance (acceptanceOf), never another task's that sorts first. A run with no plan
// rows, and a plan whose acceptance is one task's, hold one owner, the owner of the task
// standingScopeOn names. None where issue does not stand in accepting unheld.
func ownedAcceptancesOn(issue record.Issue, stored *record.StoredPlan) ([]ownedAcceptance, error) {
	if issue.Phase != phase.Accepting || issue.Hold != nil {
		return nil, nil
	}
	var owned []ownedAcceptance
	for _, s := range scopesOn(issue, stored) {
		if s.issue.Phase != phase.Accepting || s.issue.Hold != nil {
			continue
		}
		owner, role, err := acceptanceOwner(s)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(owned, func(o ownedAcceptance) bool { return o.owner == owner }) {
			owned = append(owned, ownedAcceptance{owner: owner, role: role, scope: s})
		}
	}
	return owned, nil
}

// ownedAcceptances is ownedAcceptancesOn over the plan of issue's run, read in tx, and reads no
// plan where issue does not stand in accepting unheld.
func (e *Engine) ownedAcceptances(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]ownedAcceptance, error) {
	if issue.Phase != phase.Accepting || issue.Hold != nil {
		return nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return ownedAcceptancesOn(issue, stored)
}

// acceptanceOf is owner's own acceptance of those issue stands in (ownedAcceptances), the first
// task in task id order whose acceptance owner owns, read once: the one read of each reader that
// weighs one owner's claim against the acceptance it owes, a fired backstop (ownerBackstopFired),
// a silence (ownerSilent), a ready (tellOwedAfterCatchUp), a failure (restartFailedOwner,
// forgetOwnerTold). owner "" is the issue's own architect, the owner of every task of the top
// level and of a run with no plan rows, which a silence minted before the sweep named its claim is
// of, and whose ready and failure name no claim. ok is false where owner owns none of them.
func (e *Engine) acceptanceOf(ctx context.Context, tx pgx.Tx, issue record.Issue, owner claim.Token) (ownedAcceptance, bool, error) {
	owned, err := e.ownedAcceptances(ctx, tx, issue)
	if err != nil {
		return ownedAcceptance{}, false, err
	}
	at := slices.IndexFunc(owned, func(o ownedAcceptance) bool {
		if owner == "" {
			return o.role == claim.RoleArchitect
		}
		return o.owner == owner
	})
	if at < 0 {
		return ownedAcceptance{}, false, nil
	}
	return owned[at], true, nil
}

// AcceptanceOwners is each owner of an acceptance issue stands in, as store holds the plan of its
// run in tx (ownedAcceptancesOn), in the order of the first task each owns: the release of an
// issue's pod arms the backstop of each of them its release left released (internal/daemon's
// armOwnerBackstop), and the fire of each tells that owner its own acceptance (ownerBackstopFired,
// owedOwnersStep). It answers none where an owner's claim spells no token: this is the one reader
// of the owner that drops that error, so the release arms no backstop and tells no one.
func AcceptanceOwners(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) ([]claim.Token, error) {
	if issue.Phase != phase.Accepting || issue.Hold != nil {
		return nil, nil
	}
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	owned, err := ownedAcceptancesOn(issue, stored)
	if err != nil {
		return nil, nil
	}
	owners := make([]claim.Token, 0, len(owned))
	for _, o := range owned {
		owners = append(owners, o.owner)
	}
	return owners, nil
}

// OwnAcceptancePlaces is the place of the step of each owner's own acceptance of those issue
// stands in, by the owner's claim, as store holds the plan of its run in tx: the step of the first
// task in task id order whose acceptance that owner owns (ownedAcceptancesOn, ownersAcceptance),
// the acceptance the periodic pass weighs that owner's silence against (ownerSilent,
// owedOwnersStepOn). The daemon's silence sweep keys each owner's fact on one open run
// (internal/daemon's openRuns): a sub-owner's on the open run at the place this answers for it, at
// the issue's generation, not the newest run of the parts it owns, so where a part's acceptance and
// another task's are open at once, the sub-owner's fact and the handler's judgement read one run,
// the sub-owner's own, and another task's newer run delays it nothing; an architect's on the newest
// open run of its issue whose task is no part, for which no place here is read. None where issue is
// out of the workflow or stands at no acceptance, and no plan is read then: an owner with no
// acceptance standing is owed nothing, and the sweep mints a sub-owner no fact.
func OwnAcceptancePlaces(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (map[claim.Token]record.StepPlace, error) {
	if !record.InWorkflow(issue) || issue.Phase != phase.Accepting || issue.Hold != nil {
		return nil, nil
	}
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	owned, err := ownedAcceptancesOn(issue, stored)
	if err != nil {
		return nil, err
	}
	places := make(map[claim.Token]record.StepPlace, len(owned))
	for _, o := range owned {
		if step, ok := ownersAcceptance(o.scope.walk, issue); ok {
			places[o.owner] = step.place
		}
	}
	return places, nil
}

// tellOwnersAcceptance tells the owner of issue its acceptance at the start of the step's run,
// the move into accepting or a parent's return from awaiting_children to it (start): one
// owner-step with the run the start just counted and told(at), the whole task the agent of the
// step would get, composed from where the work stands (standingPart), with pull, the pull request
// of s's task as the start has it (taskPull). An issue that stands at no acceptance of the owner's
// tells nothing.
func (e *Engine) tellOwnersAcceptance(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull, told func(Standing) string) error {
	issue := s.issue
	step, ok := ownersAcceptance(s.walk, issue)
	if !ok {
		return nil
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, issue, step, start.Starts, told(at))
}

// tellOwner queues the one notice owner-step of step, the owner's acceptance of issue, to the
// owner of step's task (noticeOwner): a part's names its task's sub-owner (record.Notice.To), the
// claim the start of the step names (startAgent), and a task of the top level and a run with no
// plan rows name none, so the daemon sends it to the issue's own architect (its noticeRecipient).
// It holds the step's role, the phase the issue stands in, task, the text the owner is told to
// work, as its Reason, and the run it tells, the step's place and starts, the count of starts that
// began its run (record.Notice.OwnerStep), which the daemon's executor holds the notice to, so a
// notice of a run that ended is never delivered. A later version of the plan can change the text
// of the task's block while the notice waits, so the executor publishes the Reason with the text
// the plan in force gives at the publish in its owners part (WithTaskText, the daemon's
// deliverNotice), as the daemon's send of a held task does. It is the one writer of the notice.
func (e *Engine) tellOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, starts int64, task string) error {
	run := stepRun(step.place, starts)
	return e.noticeOwner(ctx, tx, issue, step.place.Task, record.Notice{Kind: record.OwnerStepNotice, Role: claim.Role(step.role),
		Phase: issue.Phase, Reason: task, OwnerStep: &run})
}

// stepRun is the run of place begun by its count of starts, as an owner-step notice names it
// (record.Notice.OwnerStep): what the executor holds the notice to, and what an owner-step still
// queued is read against (record.Store.OwnerStepPending).
func stepRun(place record.StepPlace, starts int64) record.NoticeStep {
	return record.NoticeStep{Task: place.Task, Kind: place.Kind, Place: place.Place, Starts: starts}
}

// owedStep is the owner's acceptance an issue stands in whose run started and has not ended
// (owedOwnersStep): the scope of the task it is of, whose owner is the acceptance's
// (acceptanceOwner), the step, its open run and the task a resumed agent of the step is told.
type owedStep struct {
	scope TaskScope
	step  standing
	run   record.IssueStepRun
	task  string
}

// owedOwnersStep is owner's own acceptance of those issue stands in (acceptanceOf: the first task
// in task id order whose acceptance owner owns) whose run started at the issue's generation and has
// no end yet, with the task the agent of the step is told when it takes the step up again
// (resumeTaskOn). It answers false where nothing is owed: the issue stands at no acceptance of
// owner's, though another task's owner's acceptance may stand beside it; the run there has ended,
// since the owner's sign-off or a move ended it; or an owner-step of that run is still queued
// (record.Store.OwnerStepPending), which tells the owner when it publishes, so a second would only
// repeat it. An owner-step of another run holds back nothing: the executor finishes it undelivered
// when it runs.
//
// The run is read again after the queue is: under READ COMMITTED, the finish of a queued
// owner-step can commit between the two reads, and the run the first read returned then lacks
// the end of its notice that finish wrote, so the owner would be told again at once.
func (e *Engine) owedOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue, owner claim.Token) (owedStep, bool, error) {
	if !record.InWorkflow(issue) {
		return owedStep{}, false, nil
	}
	owned, ok, err := e.acceptanceOf(ctx, tx, issue, owner)
	if err != nil || !ok {
		return owedStep{}, false, err
	}
	return e.owedOwnersStepOn(ctx, tx, issue, owned.scope)
}

// owedOwnersStepOn is owedOwnersStep of issue, an issue in the workflow, on s, the scope of the
// first task whose acceptance its owner owns (ownedAcceptance.scope), which the caller read: the
// periodic pass reads the owner's run before it asks what is owed (ownerSilent), a ready asks it of
// the ready claim's own acceptance (tellOwedAfterCatchUp), and the boot's repair asks it of each
// owner in turn (ownersAcceptanceRepair).
func (e *Engine) owedOwnersStepOn(ctx context.Context, tx pgx.Tx, issue record.Issue, s TaskScope) (owedStep, bool, error) {
	step, ok := ownersAcceptance(s.walk, issue)
	if !ok {
		return owedStep{}, false, nil
	}
	isOpen := func(run record.IssueStepRun) bool {
		return run.Place == step.place && run.Run == record.RunOpen && run.Generation == issue.Generation
	}
	runs, err := e.store.StepRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return owedStep{}, false, err
	}
	open := slices.IndexFunc(runs, isOpen)
	if open < 0 {
		return owedStep{}, false, nil
	}
	starts := runs[open].Starts
	if pending, err := e.store.OwnerStepPending(ctx, tx, issue.Key, stepRun(step.place, starts)); err != nil || pending {
		return owedStep{}, false, err
	}
	if runs, err = e.store.StepRuns(ctx, tx, []string{issue.Key}); err != nil {
		return owedStep{}, false, err
	}
	open = slices.IndexFunc(runs, func(run record.IssueStepRun) bool { return isOpen(run) && run.Starts == starts })
	if open < 0 {
		return owedStep{}, false, nil
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil)
	if err != nil {
		return owedStep{}, false, err
	}
	return owedStep{scope: s, step: step, run: runs[open], task: task}, true, nil
}

// toldThisSession is the one rule of whether an owner-step of the run owed names already reached
// the owner of that acceptance, the owner of the task owed is of (acceptanceOwner), as its claim is
// ready now at launch (record.Store.OwnerStepTold, which the outbox writes as the listener takes
// the notice): published to the session the claim runs in now, whose transcript holds the message,
// at this launch or at an earlier one this launch resumed. A delivered notice row is deleted, so
// the step's row is the one record of it.
//
// The mark names the session the listener forwarded to, and a launch only where the claim the
// outbox read ran in that session (the daemon's ownerToldMark). A mark that names a session is
// decided by that session alone: a fresh session, after a loss or in the same launch whose resume
// of the session told failed, was not given the message, and the ready tells it again. Only a
// mark with no session, where the claim the outbox read recorded none, is decided by its launch,
// the count of launches of the claim the notice reached, against launch, the ready's own: a
// sub-owner's mark is weighed against that sub-owner's launch, never an architect's. A mark that
// names nobody reached nobody, and a run no owner-step reached is told again too.
func (e *Engine) toldThisSession(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, launch uint64) (bool, error) {
	told, err := e.store.OwnerStepTold(ctx, tx, issue.Key, owed.step.place)
	if err != nil || told == (record.OwnerTold{}) {
		return false, err
	}
	if told.Session == "" {
		return told.Launch == launch, nil
	}
	owner, _, err := acceptanceOwner(owed.scope)
	if err != nil {
		return false, err
	}
	session, _, err := e.store.ClaimSession(ctx, tx, owner)
	if err != nil {
		return false, err
	}
	return told.Session == session, nil
}

// tellOwedAfterCatchUp tells owner its own acceptance of those issue stands in (acceptanceOf; ""
// is the issue's own architect) again at the ready of owner's launch: an architect's after the
// catch-up written for launch, which names the acceptance that waits on this architect, and a
// task's sub-owner's, which has no catch-up. The session of launch may never have been given the
// acceptance's owner-step. So the acceptance is told again where its run started and has not ended
// and no owner-step of that run is still queued (owedOwnersStepOn), and no owner-step of that run
// reached the session owner's claim runs in (toldThisSession, which weighs a mark that names no
// session against launch, owner's own): a fresh session, a launch that does not resume the session
// told, and the launch that follows a failure of owner's claim, which forgets the mark
// (forgetOwnerTold). Another owner's acceptance beside it is that owner's to be told at its own
// ready. It is the one rule of every ready of an owner and every writer of an architect's catch-up:
// the ready (claimReady) and the hand-over's catch-up (CatchUpTheTreesOwed). path names the writer
// in the log line.
func (e *Engine) tellOwedAfterCatchUp(ctx context.Context, tx pgx.Tx, issue record.Issue, owner claim.Token, launch uint64, path string) error {
	if !record.InWorkflow(issue) {
		return nil
	}
	owned, ok, err := e.acceptanceOf(ctx, tx, issue, owner)
	if err != nil || !ok {
		return err
	}
	owed, ok, err := e.owedOwnersStepOn(ctx, tx, issue, owned.scope)
	if err != nil || !ok {
		return err
	}
	told, err := e.toldThisSession(ctx, tx, issue, owed, launch)
	if err != nil || told {
		return err
	}
	return e.tellOwedStep(ctx, tx, issue, owed, path)
}

// ownerToldAgainLine is the line each telling again of an owner's acceptance logs as its fact
// commits (tellOwedStep), which names the issue, the run and the path that told it. The check of
// the release in production reads it.
const ownerToldAgainLine = "workflow: the owner of an acceptance that no turn heard is told it again"

// tellOwedStep tells the owner of issue again the acceptance owed names, with the task a resumed
// agent of the step is told, through the one writer of the notice (tellOwner), and logs it as the
// fact commits. path names the reader that found the step owed.
func (e *Engine) tellOwedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, path string) error {
	if err := e.tellOwner(ctx, tx, issue, owed.step, owed.run.Starts, owed.task); err != nil {
		return err
	}
	e.logOnCommit(ctx, ownerToldAgainLine, "issue", issue.Key, "task", owed.step.place.Task, "kind", owed.step.place.Kind,
		"place", owed.step.place.Place, "starts", owed.run.Starts, "started", owed.run.StartedAt, "path", path)
	return nil
}

// Each path of the telling again names itself in the log line (tellOwedStep).
const (
	toldByCatchUp        = "the owner's catch-up at its launch"
	toldBySubOwnersReady = "the ready of a sub-owner's launch, which has no catch-up"
	toldByTreeCatchUp    = "a catch-up that no launch wrote: a hand-over, an adoption or a release of decisions"
	toldByPass           = "the periodic pass over a silent owner"
	toldByBackstop       = "the backstop of the owner's released pod"
	toldByRepair         = "the boot's repair of an owner a release before left failed"
	ownerBackstopLine    = "wake: the backstop of an owner's released pod tells it nothing yet; its silence is not past its bound, and the backstop is armed again at its end"
)

// OwnerSilentSince is the moment an owner has been silent since over run, the open run its silence
// is weighed over: the latest of lastStep, the owner's last step, the start of the run, and the end
// of the run's last owner-step, told or not (record.IssueStepRun.NoticeEndedAt). So the owner had
// the bound to answer the run's own notice, and a notice that reached no turn opens a silence of
// its own. It is the one rule of the three readers of an owner's silence, each of which judges it
// with OwnerSilentPast: the daemon's sweep, which keys the silence's fact on this moment over the
// run it keys that fact on (ownersSilent: for an architect the newest open run of its issue whose
// task is no part, for a sub-owner the open run of its own acceptance), and the periodic pass's
// handler (ownerSilent) and the owner's backstop (ownerBackstopFired), which each weigh it over the
// owner's own acceptance's run.
func OwnerSilentSince(lastStep time.Time, run record.IssueStepRun) time.Time {
	since := lastStep
	for _, at := range []time.Time{run.StartedAt, run.NoticeEndedAt} {
		if at.After(since) {
			since = at
		}
	}
	return since
}

// OwnerSilentPast says whether an owner silent since since is past bound at now: the one predicate
// of the three readers of OwnerSilentSince. A moment that is zero, or a bound that is none, holds
// no telling back, where PastBound answers false for both.
func OwnerSilentPast(since time.Time, bound time.Duration, now time.Time) bool {
	return since.IsZero() || bound <= 0 || PastBound(since, bound, now)
}

// ownerSilent applies one intake.WorkerSilent of an owner's claim, an architect's or a task's
// sub-owner's (the daemon's tellSilentPhaseWorkers mints one for an owner idle past the silence
// bound since OwnerSilentSince of the run it keys the fact on, with that moment: for an architect
// the newest open run of its issue whose task is no part, and for a sub-owner the open run of its
// own acceptance): the owner of an acceptance that started and has not ended
// (owedOwnersStepOn) is told that acceptance again, once for each such silence. It decides on the
// record read inside the fact's own transaction, as workerSilent does. The silence weighed is the
// claim's the fact names, against that claim's own acceptance (acceptanceOf: the first task in task
// id order whose acceptance it owns, the scope it then reads what is owed on), and over that
// acceptance's run, so of two tasks at their acceptances, a part's and one of the top level, each
// owner's silence tells its own: the issue's own architect owns a task of the top level's and a run
// with no plan rows', and a part's sub-owner the part's. A fact of a claim that owns no acceptance
// standing now spends itself and tells nothing: the sweep names the silent claim (fact.Claim), and
// a fact minted before it named one is the issue's own architect's. The owner must be up and
// between turns, in no update round, with no step after the one the sweep read and no report of its
// own session explaining its quiet, which leaves the fact unspent as workerSilent leaves it. An
// issue out of the workflow owes nothing. An owner-step of the run still queued tells nothing
// (owedOwnersStepOn), and its end starts the next silence. A silence within SilenceBound over the
// fact's bound leaves the fact unspent too: the bound of an issue waiting on another is
// WaitSilenceBound, longer than the one the sweep judged, and a later sweep mints the same fact
// again, which tells the owner once that bound has passed.
func (e *Engine) ownerSilent(ctx context.Context, tx pgx.Tx, fact intake.WorkerSilent) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return intake.Result{}, err
	}
	owned, ok, err := e.acceptanceOf(ctx, tx, *issue, fact.Claim)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	run, err := e.store.RoleRun(ctx, tx, owned.owner, *issue, owned.role)
	if err != nil {
		return intake.Result{}, err
	}
	c := run.Claim
	if c == nil || (c.State != supervise.StateReady && c.State != supervise.StateIdle) || c.UpdateRound != "" ||
		c.Step.LastStep().After(fact.LastStep) {
		return intake.Result{}, nil
	}
	now := e.now()
	if ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now) {
		return intake.Result{Unspent: true}, nil
	}
	owed, ok, err := e.owedOwnersStepOn(ctx, tx, *issue, owned.scope)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	if !OwnerSilentPast(OwnerSilentSince(fact.LastStep, owed.run), SilenceBound(*issue, fact.Bound), now) {
		return intake.Result{Unspent: true}, nil
	}
	return intake.Result{}, e.tellOwedStep(ctx, tx, *issue, owed, toldByPass)
}

// ownerBackstopFired acts on the fire of the backstop of released, the owner's claim, which the
// release of the owner's pod armed at its acceptance (the daemon's armBackstops), or which the
// first wake tick after the boot armed for an owner the release before released with none
// (the daemon's armMissedOwnerBackstops). issue is released's issue.
//
// It acts only where released's own acceptance is owed (owedOwnersStep over released's claim: the
// first task in task id order whose acceptance that claim owns), so the fire of one owner's
// backstop tells that owner's acceptance and no other task's that sorts first: an acceptance that
// ended, one whose owner-step still waits to go, which wakes the owner itself when the outbox
// delivers it, and a claim that owns no acceptance standing have nothing for the backstop to do,
// and an owner woken for nothing would hold its pod open. An owed acceptance is told by the
// silence rule the periodic pass reads (OwnerSilentSince, OwnerSilentPast),
// on the owner's claim as the store holds it whole (record.Store.RoleRun: the released claim the
// pod tables read carries no report and no step): where the owner's last report names a next
// reminder still to come, nothing is told and the backstop is armed again at that reminder; where
// the owner's silence is within the bound (WorkerSilence, SilenceBound), nothing is told and the
// backstop is armed again where that bound ends. Otherwise the owner is silent: the backstop queues
// one owner-step and the wake of the owner's claim (wakeReleased), whose start brings it back with
// the task that says why. The report's background work, which the pass reads too
// (ReportExplainsQuiet), is not read here: the release stopped the owner's process, so no
// background work of its own runs while its pod is released.
func (e *Engine) ownerBackstopFired(ctx context.Context, tx pgx.Tx, issue *record.Issue, released supervise.Claim) error {
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue, released.Token)
	if err != nil {
		return err
	}
	if !ok {
		e.logOnCommit(ctx, "wake: the backstop of an owner's released pod finds no acceptance owed to it; it wakes no one",
			"issue", issue.Key, "role", released.Role)
		return nil
	}
	now := e.now()
	nextReminder, lastStep := released.ActivityNextReminderAt, released.Step.LastStep()
	run, err := e.store.RoleRun(ctx, tx, released.Token, *issue, released.Role)
	if err != nil {
		return err
	}
	if run.Claim != nil {
		nextReminder, lastStep = run.Claim.ActivityNextReminderAt, run.Claim.Step.LastStep()
	}
	if nextReminder.After(now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, released, nextReminder, "its last report explains its wait")
	}
	since, bound := OwnerSilentSince(lastStep, owed.run), SilenceBound(*issue, e.cfg.WorkerSilence)
	if !OwnerSilentPast(since, bound, now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, released, since.Add(bound), "its silence is not past its bound")
	}
	if err := e.tellOwedStep(ctx, tx, *issue, owed, toldByBackstop); err != nil {
		return err
	}
	detail := fmt.Sprintf("the backstop armed for %s's %s came due, and its acceptance waits", issue.Key, released.Role)
	_, err = e.wakeReleased(ctx, tx, issue, released, pods.WakeBackstop, detail)
	return err
}

// armOwnerBackstopAgain arms the backstop of issue's owner, released, again, to come due at due,
// after a fire that told nothing because the owner is not silent yet (ownerBackstopFired); why
// says which. The row holds the role the owner's claim holds, architect or sub-owner, as the
// release armed it (internal/daemon's armOwnerBackstop).
func (e *Engine) armOwnerBackstopAgain(ctx context.Context, tx pgx.Tx, issue record.Issue, released supervise.Claim, due time.Time, why string) error {
	if err := e.cfg.Pods.ArmPodBackstop(ctx, tx, issue.Key, released.Token, released.Role, e.now(), due); err != nil {
		return err
	}
	e.logOnCommit(ctx, ownerBackstopLine, "issue", issue.Key, "why", why, "due", due.UTC().Format(time.RFC3339))
	return nil
}

// ownerRestart is what restartFailedOwner did for the owner of an issue's acceptance.
type ownerRestart int

const (
	// ownerLeft is an issue out of the workflow or in a tree that lingers: nothing of its
	// acceptance runs, and nothing starts its owner.
	ownerLeft ownerRestart = iota
	// ownerStopped is an issue whose task was stopped at its acceptance (stoppedAtAcceptance):
	// that stop is how the architect above a child stops an owner that fails at each start; a
	// root's owner is parked on a person's word, which the controller asks for.
	ownerStopped
	// ownerElsewhere is an issue at no acceptance of an owner's, or whose every acceptance is a
	// part's, whose owner is its task's sub-owner and no architect: the next phase start of a
	// child starts its failed architect again (reviveArchitect).
	ownerElsewhere
	// ownerRestarted is a start of the owner's claim queued now.
	ownerRestarted
	// ownerStartQueued is a start of the owner's claim that was queued already, which stands for
	// the restart.
	ownerStartQueued
)

// restartFailedOwner starts again the issue's own architect, a child's or a root's, whose claim
// failed while it owns an acceptance issue stands in (acceptanceOf: the first task in task id order
// whose acceptance it owns, a task of the top level's or a run with no plan rows'), and answers
// what it did. Beside a part's acceptance, whose owner is its task's sub-owner, the architect's own
// acceptance of a task of the top level starts it all the same. An issue whose every acceptance is
// a part's starts nothing: it answers ownerElsewhere, since the architect whose failure asks owns
// no acceptance there, and this restart starts no sub-owner. It is the one restart of a failed
// owner: the failure of the claim (claimFailed) and the boot's repair of an owner a release before
// left failed (ownersAcceptanceRepair) call it. The owner's owner-step waits for its claim, and
// nothing else starts that claim while the issue waits in accepting, so the daemon starts it again
// at once, in the caller's transaction. The start is the plain one of an issue's own architect
// (childArchitectStart), which a start already queued stands for (architectStartQueued); it
// retries the claim with fresh budgets (supervise.RequestRetry), in the session it recorded, or a
// fresh one where no store holds it any more. The owner is told its acceptance again when it runs
// again in a session no owner-step of the step's run reached (claimReady's tellOwedAfterCatchUp
// and toldThisSession).
//
// No count of restarts stops it: the claim reaches failed only after supervise's own attempts, so
// each restart is one more set of those attempts, and whoever is told of each failure stops an
// owner that fails at each start for a cause that stays: the architect above a child by stopping
// its task (stop_task), which holds the issue, or, where stop_task answers PLAN_NOT_TAKEN, by
// asking a person whether to park the child; the controller a root by asking whether to park it.
// A stopped task, or a park, leaves the issue at no acceptance, so a later failure starts nothing.
func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
	if !record.InWorkflow(issue) {
		return ownerLeft, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return ownerLeft, err
	}
	if stoppedAtAcceptance(issue) {
		return ownerStopped, nil
	}
	owned, ok, err := e.acceptanceOf(ctx, tx, issue, "")
	if err != nil {
		return ownerLeft, err
	}
	if !ok {
		return ownerElsewhere, nil
	}
	if _, ok := ownersAcceptance(owned.scope.walk, issue); !ok {
		return ownerElsewhere, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owned.owner, issue, owned.role)
	if err != nil {
		return ownerLeft, err
	}
	if architectStartQueued(run, issue.Phase) {
		return ownerStartQueued, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
		return ownerLeft, err
	}
	e.logOnCommit(ctx, "workflow: the owner of an acceptance whose claim failed starts again", "issue", issue.Key, "tree", issue.Tree)
	return ownerRestarted, nil
}

// childRestartReason is the reason of the worker-died that tells the architect above a child of
// the failure of the child's own architect, by what restartFailedOwner did (claimFailed). Where
// the daemon starts the owner again, or a start of it is queued, the reason says how the architect
// above stops an owner that fails at each start for a cause that stays: stop_task, or, where that
// answers PLAN_NOT_TAKEN, a person's word to park the child, since an architect writes backlog only
// when a person asked for it.
func childRestartReason(issue record.Issue, restart ownerRestart) string {
	start := "the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "a start of it is queued already"
	default:
		return fmt.Sprintf("%[1]s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %[1]s's next phase start", issue.Key)
	}
	return fmt.Sprintf("%[1]s's own architect failed at its acceptance, which only it is told: %[2]s, and its notices come to you until it runs again. "+
		"Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park %[1]s", issue.Key, start)
}

// rootRestartSentence is what the worker-died to the controller adds to the cause of the failure
// of a root's architect (deathReason) where restartFailedOwner started it again or found a start
// queued (claimFailed), and "" where it did neither. stop_task is the architect's, and the
// controller writes a root's backlog only on a person's word, so for an owner of a root that fails
// at each start for a cause that stays the controller asks whether to park the root.
func rootRestartSentence(issue record.Issue, restart ownerRestart) string {
	start := "so the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "and a start of it is queued already"
	default:
		return ""
	}
	return fmt.Sprintf(" It is the owner of %[1]s's acceptance, which only it is told, %[2]s. Where it fails at each start for a cause that stays, ask whether to park %[1]s.", issue.Key, start)
}

// stoppedAtAcceptance is whether issue's task was stopped at its acceptance (stop_task), which is
// how the architect above a child stops an owner that fails at each start: a later failure of the
// owner's claim starts nothing.
func stoppedAtAcceptance(issue record.Issue) bool {
	hold := issue.Hold
	return hold != nil && hold.Reason == record.HoldTaskStopped && hold.From == phase.Accepting
}

// Each path of the repair at the boot names itself in its log line (ownersAcceptanceRepair).
const (
	repairedAgentLine  = "workflow: the boot ends an acceptance run a release before started under the architect above, and starts it again under its owner"
	repairedFailedLine = "workflow: the boot starts again the owner a release before left failed at its acceptance"
)

// ownersAcceptanceRepair is the repair, at each boot after its boot fact (intake.DaemonBooted), of
// each acceptance of an owner that a release before this one left with no owner at work
// (intake.OwnersAcceptanceRepair). It reads each issue of the project in the workflow that stands
// at an owner's acceptance, outside a lingering tree, and repairs the acceptance of each owner of
// one in turn (ownedAcceptances, ownersAcceptance), each on its own first task's acceptance
// (repairOwnersAcceptance), so a part's acceptance and one of the top level beside it are each
// repaired for their own owner. A run with no plan rows and an issue whose acceptance is one
// task's repair that one owner's.
//
// A second apply finds nothing more to repair: run 2 names the owner, and the start is queued.
func (e *Engine) ownersAcceptanceRepair(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	// standingOwner is an owner of an acceptance the issue stands in, with the step of it.
	type standingOwner struct {
		owned ownedAcceptance
		step  standing
	}
	for _, issue := range issues {
		if !record.InWorkflow(issue) {
			continue
		}
		owned, err := e.ownedAcceptances(ctx, tx, issue)
		if err != nil {
			return err
		}
		var owners []standingOwner
		for _, o := range owned {
			if step, ok := ownersAcceptance(o.scope.walk, issue); ok {
				owners = append(owners, standingOwner{owned: o, step: step})
			}
		}
		if len(owners) == 0 {
			continue
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			if err != nil {
				return err
			}
			continue
		}
		for _, o := range owners {
			if err := e.repairOwnersAcceptance(ctx, tx, issue, o.owned, o.step); err != nil {
				return err
			}
		}
	}
	return nil
}

// repairOwnersAcceptance repairs at the boot (ownersAcceptanceRepair) the acceptance o's owner
// owns of issue, step, the step of o's first task's acceptance:
//
//   - An open run whose stored agent is not that owner: the release before started it under the
//     architect above the issue (its acceptingAgent). That run ends stopped, and run 2 of the
//     acceptance starts under the owner (startStandingStep, whose start ends the run its place
//     held), so Dispatch keeps run 1 with the agent it named and its end, and run 2 names the
//     owner. The owner is told run 2 as one owner-step, with the task of the acceptance
//     (resumeTaskOn). The record is never rewritten in place.
//   - An owner whose claim failed with no start of it queued, whatever the acceptance's run: the
//     release before told the architect above of the failure and started nothing at the
//     acceptance. The one restart of a failed owner queues a start of the claim
//     (restartFailedOwner), and the owner is told its acceptance once where its run is open
//     (tellOwedStep), unless an owner-step of the run is still queued (owedOwnersStepOn), as run
//     2's is where the first repair ran too. A part's sub-owner is no owner that restart starts.
func (e *Engine) repairOwnersAcceptance(ctx context.Context, tx pgx.Tx, issue record.Issue, o ownedAcceptance, step standing) error {
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	if start.Run == record.RunOpen && start.Agent != string(o.owner) {
		if err := e.restartOwnersRun(ctx, tx, o.scope, step, start.Agent); err != nil {
			return err
		}
	}
	if o.role != claim.RoleArchitect {
		return nil
	}
	run, err := e.store.RoleRun(ctx, tx, o.owner, issue, o.role)
	if err != nil {
		return err
	}
	if run.Claim == nil || run.Claim.State != supervise.StateFailed {
		return nil
	}
	if restart, err := e.restartFailedOwner(ctx, tx, issue); err != nil || restart != ownerRestarted {
		return err
	}
	if owed, ok, err := e.owedOwnersStepOn(ctx, tx, issue, o.scope); err != nil {
		return err
	} else if ok {
		if err := e.tellOwedStep(ctx, tx, issue, owed, toldByRepair); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, repairedFailedLine, "issue", issue.Key, "tree", issue.Tree)
	return nil
}

// restartOwnersRun ends the open run of issue's acceptance, step, which a release before started
// under agent, an architect above the owner, and starts run 2 of it under the owner, telling the
// owner run 2 with the task of the acceptance (ownersAcceptanceRepair).
func (e *Engine) restartOwnersRun(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, agent string) error {
	issue := s.issue
	if err := e.startStandingStep(ctx, tx, s); err != nil {
		return err
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	if err := e.tellOwner(ctx, tx, issue, step, start.Starts, task); err != nil {
		return err
	}
	e.logOnCommit(ctx, repairedAgentLine, "issue", issue.Key, "tree", issue.Tree, "agent", agent, "starts", start.Starts)
	return nil
}

// forgetOwnerTold clears whom the owner-step of owner's own acceptance of issue reached
// (acceptanceOf: the first task in task id order whose acceptance owner owns, "" for the issue's
// own architect; record.Store.ForgetOwnerStepTold), at the failure of owner's claim (claimFailed),
// and no other owner's beside it, whose claim did not fail. The launch that follows a failure is
// then told the acceptance once at its ready (tellOwedAfterCatchUp), whatever session it resumes:
// the failed process may have died before it read the notice. For an architect that launch is the
// daemon's restart (restartFailedOwner) or the operator's retry; a sub-owner's failure starts
// nothing here, and the next launch of its claim is told. An issue at no acceptance of owner's
// clears nothing.
func (e *Engine) forgetOwnerTold(ctx context.Context, tx pgx.Tx, issue record.Issue, owner claim.Token) error {
	owned, ok, err := e.acceptanceOf(ctx, tx, issue, owner)
	if err != nil || !ok {
		return err
	}
	step, ok := ownersAcceptance(owned.scope.walk, issue)
	if !ok {
		return nil
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	return e.store.ForgetOwnerStepTold(ctx, tx, issue.Key, stepRun(step.place, start.Starts))
}

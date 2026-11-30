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

// An owner's step is a step of the key owner, of any role, or a retro the owner does: the issue's
// own architect (record.OwnerClaim) does it, and no worker runs it. A step of any role can carry
// the key owner, at any place of the task, and the retro is the owner's where the task's last step
// of the type implementation is the owner's or the task has none (Walk.OwnerAt); on the default
// steps the one such step is the acceptance `acceptance:owner`. The owner ends a step with
// complete_step, and its acceptance also with sign_off or request_backward_move. Its start tells
// that architect the step once, as the notice owner-step with the task a worker of the step would
// get (startStep, from every start path: a transition, a task started again, a held retro, a
// return out of awaiting_children and a re-admission's promotion), beside the reviewer's
// phase-finished at an acceptance.
//
// One notice can reach no turn: it can be dropped, refused at its publish, or delivered to an
// agent that died or lost its session before it read it, and the release of the owner's pod then
// leaves the step waiting with nothing that will tell anyone. So the daemon tells the step again,
// with one owner-step, where no turn of the owner heard it, by these paths, each through one
// writer (tellOwedStep):
//
//   - after each catch-up of the owner, to a session the told mark says was not told
//     (tellOwedAfterCatchUp, toldThisSession): the catch-up at each ready of its claim
//     (claimReady), where a fresh session, a launch that does not resume the session the last
//     owner-step reached and the launch the operator's retry make are told, and the catch-up that
//     no launch wrote, a hand-over of what the tree keeps among them (CatchUpTheTreesOwed);
//   - the periodic pass over an owner silent past the bound (ownerSilent), which the daemon's
//     silence sweep mints for an architect idle over an open run of its issue;
//   - the fire of the backstop that the release of the owner's pod arms at its step
//     (ownerBackstopFired), which wakes the owner too, and the fire of the backstop that the first
//     wake tick after the boot arms for an owner the release before released with none (the
//     daemon's armMissedOwnerBackstops), which then acts as that backstop;
//   - the operator's retry of the owner's claim (restart, retellOwnersStep);
//   - and the boot's repair of an acceptance a release before left with no owner at work
//     (ownersAcceptanceRepair): run 2 of a run that release started under the architect above,
//     and an owner it left failed, which is started again.
//
// No path tells while an owner-step of the same run waits to go (owedOwnersStep), and a path that
// finds the owner's last report explaining its wait tells nothing until that report's bound has
// passed (ReportExplainsQuiet). The owner's silence runs from the latest of its last step, the
// run's start and the end of the run's last owner-step, told or not (OwnerSilentSince,
// record.IssueStepRun.NoticeEndedAt), so a notice that reached no turn opens a silence of its own.

// ownersStep is the owner's step issue stands in on w, the walk of its run: the step of a place the
// owner works (standingStep, standing.owner), unheld, of an issue in the workflow. On plan rows
// that is a step of the key owner of any role, or the retro of a task whose last step of the type
// implementation is the owner's (Walk.OwnerAt); a run with no plan rows walks the default steps,
// whose acceptance is the owner's.
func ownersStep(w Walk, issue record.Issue) (standing, bool) {
	if issue.Hold != nil || !record.InWorkflow(issue) {
		return standing{}, false
	}
	step, ok := standingStep(w, issue)
	if !ok || !step.owner {
		return standing{}, false
	}
	return step, true
}

// ownersAcceptance is the owner's step issue stands in on w where it is an acceptance
// (ownersStep at accepting): the one step of the owner's a release before this one ran, which the
// boot's repair reads (ownersAcceptanceRepair).
func ownersAcceptance(w Walk, issue record.Issue) (standing, bool) {
	step, ok := ownersStep(w, issue)
	if !ok || step.at != phase.Accepting {
		return standing{}, false
	}
	return step, true
}

// tellOwner queues the one notice owner-step of step, a step or a retro the owner of issue's task
// does (standing.owner), to the owner (record.OwnerStepNotice): the step's role ("" for the retro,
// which is no step of the plan), the phase the issue stands in (the retro's for the retro, which a
// closed issue's retro after its close no longer stands in), task, the text the owner is told
// to work, and the run it tells — the step's place and starts, the count of starts that began its
// run, as its caller read it (record.Notice.OwnerStep) — which the daemon's executor holds the
// notice to, so a notice of a run that ended is never delivered. It is the one writer of the
// notice. The start of every run of the owner's tells through it (startStep), and so do the retry
// of the owner's step, which starts no run (retellOwnersStep), the telling again of a step no
// turn heard (tellOwedStep), the close of an issue whose retro's owner-step reached no session
// (tellOwnersRetroAgain), and the end of a merge forward a step of the owner's waited for
// (tellWaitingStepAgain).
func (e *Engine) tellOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, starts int64, task string) error {
	role, at := claim.Role(step.role), issue.Phase
	if step.place.Kind == record.PlaceRetro {
		role, at = "", phase.Retro
	}
	run := stepRun(step.place, starts)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.OwnerStepNotice, Role: role, Phase: at,
		Reason: task, OwnerStep: &run})
}

// retellOwnersStep tells the owner of issue, standing on w, its step again with the task told
// composes from where the work stands (standingPart), at the operator's retry of its claim
// (restart), and starts no run. It tells nothing where issue stands at no step of the owner's
// (standing.owner), and nothing while an owner-step of the step's open run still waits in the
// outbox (record.Store.OwnerStepPending): a retry starts no run, so a second would tell the owner
// its step twice; one of another run holds back nothing, since the executor finishes it
// undelivered.
func (e *Engine) retellOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, told func(Standing) string) error {
	step, ok := standingStep(w, issue)
	if !ok || !step.owner {
		return nil
	}
	run, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	if pending, err := e.store.OwnerStepPending(ctx, tx, issue.Key, stepRun(step.place, run.Starts)); err != nil || pending {
		return err
	}
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, issue, step, run.Starts, told(at))
}

// stepRun is the run of place begun by its count of starts, as an owner-step notice names it
// (record.Notice.OwnerStep): what the executor holds the notice to, and what an owner-step still
// queued is read against (record.Store.OwnerStepPending).
func stepRun(place record.StepPlace, starts int64) record.NoticeStep {
	return record.NoticeStep{Task: place.Task, Kind: place.Kind, Place: place.Place, Starts: starts}
}

// openRunOf says of a run of an issue's steps (record.Store.StepRuns) whether it is the open run
// of place at generation: the run of an owner's step that a telling of it names (owedOwnersStep,
// tellWaitingStepAgain).
func openRunOf(place record.StepPlace, generation uint64) func(record.IssueStepRun) bool {
	return func(run record.IssueStepRun) bool {
		return run.Place == place && run.Run == record.RunOpen && run.Generation == generation
	}
}

// owedStep is the owner's step an issue stands in whose run started and has not ended
// (owedOwnersStep): the step, its open run and the task a resumed agent of the step is told.
type owedStep struct {
	step standing
	run  record.IssueStepRun
	task string
}

// owedOwnersStep is the owner's step issue stands in (ownersStep: a step of the key owner of any
// role, a retro the owner does, or the default steps' acceptance of a run with no plan rows) whose
// run started at the issue's generation and has no end yet, with the task the owner is told when it
// takes the step up again (owedTask). It answers false where nothing is owed: the
// issue stands at no step of the owner's (a worker's place, a held issue, one its plan holds); the
// run there has ended, since the owner's sign-off or a move ended it; or an owner-step of that run
// is still queued (record.Store.OwnerStepPending), which tells the owner when it publishes, so a
// second would only repeat it. An owner-step of another run holds back nothing: the executor
// finishes it undelivered when it runs.
//
// An issue out of the workflow stands at no step, but the retro after its close can be the
// owner's (ownersRetroAfterClose): that retro is owed, at the retro's place on the walk of the run
// that owes it, with that run's count of starts and the retro's task after the close, until the run
// ends by the owner's rated report or by its bound (retroBoundEnded). So every path that tells an
// owner's step tells that retro through here too, past its own reading of an issue out of the
// workflow.
//
// The run is read again after the queue is: under READ COMMITTED, the finish of a queued
// owner-step can commit between the two reads, and the run the first read returned then lacks
// the end of its notice that finish wrote, so the owner would be told again at once.
func (e *Engine) owedOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (owedStep, bool, error) {
	stood, w, step, ok, err := e.ownersStepNow(ctx, tx, issue)
	if err != nil || !ok {
		return owedStep{}, false, err
	}
	isOpen := openRunOf(step.place, stood.Generation)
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
	var task string
	if record.InWorkflow(issue) {
		task, err = e.owedTask(ctx, tx, issue, w, step)
	} else {
		var pr *record.PullRequest
		if pr, err = e.store.PullRequestRow(ctx, tx, issue.Key); err == nil {
			task, err = e.ownersRetroAfterCloseTask(ctx, tx, issue, stood, w, pr)
		}
	}
	if err != nil {
		return owedStep{}, false, err
	}
	return owedStep{step: step, run: runs[open], task: task}, true, nil
}

// ownersStepNow is the owner's step issue stands at, with the issue as it stands in that step and
// the walk of the run that step is of: in the workflow, issue itself, the walk of its run and the
// step it stands in there (ownersStep), and out of it the retro after its close where the owner does
// it (ownersRetroAfterClose). ok is false where the issue stands at no step of its owner's; a held
// issue stands at none, and its walk is not read.
func (e *Engine) ownersStepNow(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, Walk, standing, bool, error) {
	if !record.InWorkflow(issue) {
		return e.ownersRetroAfterClose(ctx, tx, issue)
	}
	if issue.Hold != nil {
		return record.Issue{}, Walk{}, standing{}, false, nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return record.Issue{}, Walk{}, standing{}, false, err
	}
	step, ok := ownersStep(w, issue)
	if !ok {
		return record.Issue{}, Walk{}, standing{}, false, nil
	}
	return issue, w, step, true, nil
}

// ownersRetroAfterClose is the retro after the close of issue, an issue out of the workflow, where
// its agent is the owner: the issue's open retro after its close whose agent, the claim its close
// kept, is the owner's claim (record.OwnersOpenRetro). It answers the issue as it stood in that
// retro (retroStood), the walk of the run that owes it and the retro's step there (retroStep),
// marked the owner's; ok is false where the issue has no open retro after its close, where another
// agent's claim does it, and where the walk of its run holds no retro.
func (e *Engine) ownersRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, Walk, standing, bool, error) {
	open, err := record.OwnersOpenRetro(ctx, e.store, tx, issue)
	if err != nil || open == nil {
		return record.Issue{}, Walk{}, standing{}, false, err
	}
	stood := retroStood(issue, open.Generation)
	w, err := e.walk(ctx, tx, stood)
	if err != nil {
		return record.Issue{}, Walk{}, standing{}, false, err
	}
	step, ok := retroStep(w, stood)
	if !ok {
		return record.Issue{}, Walk{}, standing{}, false, nil
	}
	step.owner = true
	return stood, w, step, true, nil
}

// owedTask is the task the owner of issue is told when its step, standing on w, is told again: the
// text the step's start told it, which enter wrote on the step's phases row (record.PhaseRow.EntryTask,
// the row of the place's role at the step's own place, startOwnersStep), and, where no such row
// holds one — an acceptance of a run with no plan rows, whose start raises no entry, or a run a
// release before started — the resume task of the place (resumeTaskOn).
func (e *Engine) owedTask(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, step standing) (string, error) {
	if w.Stored {
		rows, err := e.store.Phases(ctx, tx, issue.Key)
		if err != nil {
			return "", err
		}
		worker, _ := w.workerAt(w.Place)
		if row, found := record.StepRowOf(rows, worker.Role, step.place.Task, step.place.Place); found == record.RowOfTheStep && row.EntryTask != "" {
			return row.EntryTask, nil
		}
	}
	return e.resumeTaskOn(ctx, tx, issue, w)
}

// toldThisSession is whether an owner-step of the run owed names already reached the owner of
// issue as its claim is ready now at launch (record.Store.OwnerStepTold, which the outbox writes as
// the listener takes the notice), by the one rule of told (toldNow). A delivered notice row is
// deleted, so the step's row is the one record of it.
func (e *Engine) toldThisSession(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, launch uint64) (bool, error) {
	told, err := e.store.OwnerStepTold(ctx, tx, issue.Key, owed.step.place)
	if err != nil {
		return false, err
	}
	return toldNow(ctx, tx, e.store, issue, told, launch)
}

// toldNow is the one rule of whether a message whose mark is told (record.OwnerTold: an owner-step
// of a step's run, or a merge forward's ask, record.MergeForward.Told) reached the owner of issue
// as its claim is ready now at launch: published to the session the claim runs in now, whose
// transcript holds the message, at this launch or at an earlier one this launch resumed. The
// owner's catch-up reads it for each (tellOwedAfterCatchUp, untoldMergeForward).
//
// The mark names the session the listener forwarded to, and a launch only where the claim the
// outbox read ran in that session (the daemon's ownerToldMark). A mark that names a session is
// decided by that session alone: a fresh session, after a loss or in the same launch whose resume
// of the session told failed, was not given the message, and the catch-up tells it again. Only a
// mark with no session, where the claim the outbox read recorded none, is decided by its launch. A
// mark that names nobody reached nobody, and a message no session holds is told again too.
func toldNow(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, told record.OwnerTold, launch uint64) (bool, error) {
	if told == (record.OwnerTold{}) {
		return false, nil
	}
	if told.Session == "" {
		return told.Launch == launch, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return false, nil
	}
	session, err := store.ClaimSession(ctx, tx, owner)
	if err != nil {
		return false, err
	}
	return told.Session == session, nil
}

// tellOwedAfterCatchUp tells the owner of issue its step after a catch-up written for launch: the
// catch-up names the step that waits on this architect, and the session of launch may never have
// been given its owner-step. So the step is told again after it where its run started and has not
// ended and no owner-step of that run is still queued (owedOwnersStep), and no owner-step of that
// run reached the session the claim runs in (toldThisSession): a fresh session, a launch that does
// not resume the session told, and the launch the operator's retry makes. It is the one rule of
// every writer of a catch-up: the ready (claimReady) and the hand-over's catch-up
// (CatchUpTheTreesOwed). path names the writer in the log line.
func (e *Engine) tellOwedAfterCatchUp(ctx context.Context, tx pgx.Tx, issue record.Issue, launch uint64, path string) error {
	owed, ok, err := e.owedOwnersStep(ctx, tx, issue)
	if err != nil || !ok {
		return err
	}
	if told, err := e.toldThisSession(ctx, tx, issue, owed, launch); err != nil || told {
		return err
	}
	return e.tellOwedStep(ctx, tx, issue, owed, path)
}

// ownerToldAgainLine is the line each telling again of an owner's step logs as its fact commits
// (tellOwedStep), which names the issue, the run and the path that told it. The check of the
// release in production reads it, for the acceptance, the owner's step on the default steps, so
// its words are the ones that check reads.
const ownerToldAgainLine = "workflow: the owner of an acceptance that no turn heard is told it again"

// tellOwedStep tells the owner of issue again the step owed names, with the task a resumed agent of
// the step is told, through the one writer of the notice (tellOwner), and logs it as the fact
// commits. path names the reader that found the step owed.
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
	toldByCatchUp     = "the owner's catch-up at its launch"
	toldByTreeCatchUp = "a catch-up that no launch wrote: a hand-over, an adoption or a release of decisions"
	toldByPass        = "the periodic pass over a silent owner"
	toldByBackstop    = "the backstop of the owner's released pod"
	toldByRepair      = "the boot's repair of an owner a release before left failed"
)

// OwnerSilentSince is the moment the owner of run's step has been silent since: the latest
// of lastStep, the owner's last step, the start of the run, and the end of the run's last
// owner-step, told or not (record.IssueStepRun.NoticeEndedAt). So the owner had the bound to answer
// the run's own notice, and a notice that reached no turn opens a silence of its own. It is the
// one rule of the three readers of an owner's silence: the daemon's sweep, which keys the
// silence's fact on this moment (ownersSilent), the periodic pass's handler (ownerSilent) and the
// owner's backstop (ownerBackstopFired), each of which judges it with OwnerSilentPast.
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

// ownerSilent applies one intake.WorkerSilent of an architect's claim (the daemon's
// tellSilentPhaseWorkers mints one for an architect idle past the silence bound since
// OwnerSilentSince of the open run of its issue, keyed on that run and that moment): the owner of
// a step of its own that started and has not ended (owedOwnersStep) is told that step again, once
// for each such silence. It decides on the record read inside the fact's own transaction, as
// workerSilent does. The claim is the issue's own architect (record.OwnerClaim), the one the
// notice goes to: up and between turns, in no update round, with no step after the one the sweep
// read and no report of its own session explaining its quiet, which leaves the fact unspent as
// workerSilent leaves it. An owner-step of the run still queued tells nothing (owedOwnersStep), and
// its end starts the next silence. A silence within SilenceBound over the fact's bound leaves the
// fact unspent too: the bound of an issue waiting on another is WaitSilenceBound, longer than the
// one the sweep judged, and a later sweep mints the same fact again, which tells the owner once
// that bound has passed.
func (e *Engine) ownerSilent(ctx context.Context, tx pgx.Tx, fact intake.WorkerSilent) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil {
		return intake.Result{}, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue.Key, claim.RoleArchitect, issue.Generation)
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
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	if !OwnerSilentPast(OwnerSilentSince(fact.LastStep, owed.run), SilenceBound(*issue, fact.Bound), now) {
		return intake.Result{Unspent: true}, nil
	}
	return intake.Result{}, e.tellOwedStep(ctx, tx, *issue, owed, toldByPass)
}

// ownerBackstopFired acts on the fire of the backstop of released, the owner's claim, which the
// release of the owner's pod armed at a step of its own (the daemon's armBackstops), or which the
// first wake tick after the boot armed for an owner the release before released with none
// (the daemon's armMissedOwnerBackstops). issue is released's issue.
//
// It acts only where the step is owed (owedOwnersStep): a step that ended, or one whose
// owner-step still waits to go, which wakes the owner itself when the outbox delivers it, has
// nothing for the backstop to do, and an owner woken for nothing would hold its pod open. An owed
// step is told by the silence rule the periodic pass reads (OwnerSilentSince, OwnerSilentPast),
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
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue)
	if err != nil {
		return err
	}
	if !ok {
		e.logOnCommit(ctx, "wake: the backstop of an owner's released pod finds no step of its own owed to it; it wakes no one",
			"issue", issue.Key, "role", released.Role)
		return nil
	}
	now := e.now()
	nextReminder, lastStep := released.ActivityNextReminderAt, released.Step.LastStep()
	run, err := e.store.RoleRun(ctx, tx, released.Token, issue.Key, claim.RoleArchitect, issue.Generation)
	if err != nil {
		return err
	}
	if run.Claim != nil {
		nextReminder, lastStep = run.Claim.ActivityNextReminderAt, run.Claim.Step.LastStep()
	}
	if nextReminder.After(now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, released.Token, nextReminder, "its last report explains its wait")
	}
	since, bound := OwnerSilentSince(lastStep, owed.run), SilenceBound(*issue, e.cfg.WorkerSilence)
	if !OwnerSilentPast(since, bound, now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, released.Token, since.Add(bound), "its silence is not past its bound")
	}
	if err := e.tellOwedStep(ctx, tx, *issue, owed, toldByBackstop); err != nil {
		return err
	}
	detail := fmt.Sprintf("the backstop armed for %s's architect came due, and its step waits", issue.Key)
	_, err = e.wakeReleased(ctx, tx, issue, released, pods.WakeBackstop, detail)
	return err
}

// armOwnerBackstopAgain arms the backstop of issue's owner, its claim owner, again, to come due at
// due, after a fire that told nothing because the owner is not silent yet (ownerBackstopFired);
// why says which, and the log line names it.
func (e *Engine) armOwnerBackstopAgain(ctx context.Context, tx pgx.Tx, issue record.Issue, owner claim.Token, due time.Time, why string) error {
	if err := e.cfg.Pods.ArmPodBackstop(ctx, tx, issue.Key, owner, claim.RoleArchitect, e.now(), due); err != nil {
		return err
	}
	e.logOnCommit(ctx, "wake: the backstop of an owner's released pod tells it nothing yet, and is armed again", "issue", issue.Key, "why", why,
		"due", due.UTC().Format(time.RFC3339))
	return nil
}

// ownerRestart is what restartFailedOwner did for the owner of an issue's step.
type ownerRestart int

const (
	// ownerLeft is an issue out of the workflow or in a tree that lingers: nothing of its step
	// runs, and nothing starts its owner.
	ownerLeft ownerRestart = iota
	// ownerStopped is an issue whose task was stopped at a step of the owner's (stoppedAtOwnersStep):
	// that stop is how the architect above a child stops an owner that fails at each start.
	ownerStopped
	// ownerElsewhere is an issue at no step of its owner's: the next phase start of a child starts
	// its failed architect again (reviveArchitect).
	ownerElsewhere
	// ownerRestarted is a start of the owner's claim queued now.
	ownerRestarted
	// ownerStartQueued is a start of the owner's claim that was queued already, which stands for
	// the restart.
	ownerStartQueued
)

// restartFailedOwner starts again the owner of issue's step (record.OwnerClaim), a child's own
// architect or a root's, whose claim failed while issue stands at a step of its own (ownersStep:
// a step of the key owner of any role, a retro the owner does, the default acceptance), and
// answers what it did. It is the one restart of a failed owner: the failure of the claim
// (claimFailed) and the boot's repair of an owner a release before left failed
// (ownersAcceptanceRepair) call it. The owner's owner-step waits for its claim, and nothing else
// starts that claim while the issue waits at the owner's step, since no phase start comes there
// until the owner ends it, so the daemon starts it again at once, in the caller's transaction. The
// start is the plain one of an issue's own architect (childArchitectStart), which a start already
// queued stands for (architectStartQueued); it retries the claim with fresh budgets
// (supervise.RequestRetry), in the session it recorded, or a fresh one where no store holds it any
// more. The owner is told its step again when it runs again in a session no owner-step of the
// step's run reached (claimReady's owedOwnersStep and toldThisSession).
//
// No count of restarts stops it: the claim reaches failed only after supervise's own attempts, so
// each restart is one more set of those attempts, and whoever is told of each failure stops a
// failing owner: the architect above a child by stopping its task (stop_task), which holds the
// issue, or, where stop_task answers PLAN_NOT_TAKEN, by its status write backlog on a person's word,
// which takes the issue out of the workflow; the controller a root by its backlog write, also on a
// person's word. Either leaves the issue at no step of the owner's, so a later failure starts
// nothing. A caller reads noStartOfItsOwn first: a failure whose cause starts nothing by itself is
// not restarted.
//
// An issue out of the workflow whose retro after its close is its owner's (ownersRetroAfterClose)
// gets the start of that retro instead (restartRetroOwner), its tree lingering or not: the close
// kept the owner's claim for it, and the retro ends at its bound should nobody report it.
func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
	if !record.InWorkflow(issue) {
		return e.restartRetroOwner(ctx, tx, issue)
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return ownerLeft, err
	}
	if stoppedAtOwnersStep(issue) {
		return ownerStopped, nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	if _, ok := ownersStep(w, issue); !ok {
		return ownerElsewhere, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return ownerElsewhere, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue.Key, claim.RoleArchitect, issue.Generation)
	if err != nil {
		return ownerLeft, err
	}
	if architectStartQueued(run, issue.Phase) {
		return ownerStartQueued, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
		return ownerLeft, err
	}
	e.logOnCommit(ctx, "workflow: the owner of a step whose claim failed starts again", "issue", issue.Key, "tree", issue.Tree, "phase", issue.Phase)
	return ownerRestarted, nil
}

// restartRetroOwner starts again the owner of the retro after the close of issue, an issue out of
// the workflow (ownersRetroAfterClose), whose claim failed, and answers what it did. The start is
// the start of the retro after the close (record.SuperviseRequest.RetroRun), of the owner's claim,
// which the outbox fences on the run's open retro and its agent (internal/daemon's retroHolds) and
// which only launches the claim: it carries no task, and the launch's ready tells the retro's
// owner-step to a session that was not told it (claimReady, tellOwedAfterCatchUp), so that
// owner-step is the one delivery of the retro. Never the plain start of an issue's own architect
// (childArchitectStart), which the outbox finishes without acting on an issue out of the workflow.
// A start of that retro of the owner's claim already queued stands for it.
func (e *Engine) restartRetroOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
	stood, _, _, ok, err := e.ownersRetroAfterClose(ctx, tx, issue)
	if err != nil || !ok {
		return ownerLeft, err
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return ownerLeft, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue.Key, claim.RoleArchitect, issue.Generation)
	if err != nil {
		return ownerLeft, err
	}
	if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
		return queued.Request.Op == "start" && queued.Request.RetroRun == stood.Generation
	}) {
		return ownerStartQueued, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Claim: owner,
		Generation: issue.Generation, RetroRun: stood.Generation}); err != nil {
		return ownerLeft, err
	}
	e.logOnCommit(ctx, "workflow: the owner of a retro after a close whose claim failed starts again", "issue", issue.Key, "tree", issue.Tree,
		"run", stood.Generation)
	return ownerRestarted, nil
}

// ownersStepWords is the step of the owner's issue stands at, as a worker-died about its owner
// names it (childRestartReason, rootRestartSentence): its acceptance in accepting, its retro in
// the retro, its retro after its close on a done issue, and its own step at any other step.
func ownersStepWords(issue record.Issue) string {
	switch issue.Phase {
	case phase.Accepting:
		return "its acceptance"
	case phase.Retro:
		return "its retro"
	case phase.Done:
		return "its retro after its close"
	}
	return "its own step"
}

// ownerStopWords is the sentence of how the owner of issue's step that fails at each start is
// stopped, as a worker-died about it says (childRestartReason, rootRestartSentence), stopper being
// the sentence of what the reader does: on a done issue the retro after its close ends at its bound
// should nobody report it (RetroAfterCloseBound), and nothing else stops it.
func ownerStopWords(issue record.Issue, stopper string) string {
	if issue.Phase == phase.Done {
		return fmt.Sprintf("The retro ends at its bound, %d hours after it started, should nobody report it.", int(RetroAfterCloseBound.Hours()))
	}
	return stopper
}

// childRestartReason is the reason of the worker-died that tells the architect above a child of
// the failure of the child's own architect, by what restartFailedOwner did (claimFailed). Where
// the daemon starts the owner again, or a start of it is queued, the reason says how the architect
// above stops an owner that fails at each start for a cause that stays (ownerStopSentence):
// stop_task, or, where that answers PLAN_NOT_TAKEN, a person's word to park the child, since an
// architect writes backlog only when a person asked for it.
func childRestartReason(issue record.Issue, restart ownerRestart) string {
	stop := ownerStopWords(issue, fmt.Sprintf(ownerStopSentence, issue.Key))
	switch restart {
	case ownerRestarted:
		return fmt.Sprintf("%s's own architect failed at %s, which only it is told: the daemon starts it again now, and its notices come to you until it runs again. %s",
			issue.Key, ownersStepWords(issue), stop)
	case ownerStartQueued:
		return fmt.Sprintf("%s's own architect failed at %s, which only it is told: a start of it is queued already, and its notices come to you until it runs again. %s",
			issue.Key, ownersStepWords(issue), stop)
	default:
		return fmt.Sprintf("%s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %s's next phase start",
			issue.Key, issue.Key)
	}
}

// ownerStopSentence is how the architect above stops a child's owner that fails at each start of
// its step for a cause that stays (childRestartReason); %s is the child's key.
const ownerStopSentence = "Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park %s"

// rootRestartSentence is what the worker-died to the controller adds to the cause of the failure
// of a root's architect (deathReason) where restartFailedOwner started it again or found a start
// queued (claimFailed), and "" where it did neither. stop_task is the architect's, and the
// controller writes a root's backlog only on a person's word, so for an owner of a root that fails
// at each start for a cause that stays the controller asks whether to park the root.
func rootRestartSentence(issue record.Issue, restart ownerRestart) string {
	stop := ownerStopWords(issue, fmt.Sprintf("Where it fails at each start for a cause that stays, ask whether to park %s.", issue.Key))
	switch restart {
	case ownerRestarted:
		return fmt.Sprintf(" It is the owner of %s's step at %s, which only it is told, so the daemon starts it again now. %s",
			issue.Key, ownersStepWords(issue), stop)
	case ownerStartQueued:
		return fmt.Sprintf(" It is the owner of %s's step at %s, which only it is told, and a start of it is queued already. %s",
			issue.Key, ownersStepWords(issue), stop)
	default:
		return ""
	}
}

// stoppedAtOwnersStep is whether issue's task was stopped at a step of its owner's (stop_task):
// held for its stopped task from a phase the owner worked (record.Issue.RoleAt of the phase its
// hold left is the architect, the running role the held issue keeps), which is how the architect
// above a child stops an owner that fails at each start: a later failure of the owner's claim
// starts nothing. A stop at admitted is none: the architect works admitted as itself, and no step
// stands there, so a failure there is told as at any place the owner does not work
// (ownerElsewhere), as record.Issue.OwnersPlace answers no owner's place at admitted.
func stoppedAtOwnersStep(issue record.Issue) bool {
	hold := issue.Hold
	return hold != nil && hold.Reason == record.HoldTaskStopped && hold.From != phase.Admitted && issue.RoleAt(hold.From) == claim.RoleArchitect
}

// Each path of the repair at the boot names itself in its log line (ownersAcceptanceRepair).
const (
	repairedAgentLine  = "workflow: the boot ends an acceptance run a release before started under the architect above, and starts it again under its owner"
	repairedFailedLine = "workflow: the boot starts again the owner a release before left failed at its acceptance"
)

// ownersAcceptanceRepair is the repair, at each boot after its boot fact (intake.DaemonBooted), of
// each acceptance of an owner that a release before this one left with no owner at work
// (intake.OwnersAcceptanceRepair). It reads each issue of the project in the workflow that stands
// at its owner's acceptance (ownersAcceptance), outside a lingering tree:
//
//   - An open run whose stored agent is not the owner (record.OwnerClaim): the release before
//     started it under the architect above the issue (its acceptingAgent). That run ends stopped,
//     and run 2 of the acceptance starts under the owner (startStandingStep, whose start ends the
//     run its place held), so Dispatch keeps run 1 with the agent it named and its end, and run 2
//     names the owner. The owner is told run 2 as one owner-step, with the task of the acceptance
//     (resumeTaskOn). The record is never rewritten in place.
//   - An owner whose claim failed with no start of it queued, whatever the acceptance's run: the
//     release before told the architect above of the failure and started nothing at the
//     acceptance. The one restart of a failed owner queues a start of the claim
//     (restartFailedOwner), and the owner is told its acceptance once where its run is open
//     (tellOwedStep), unless an owner-step of the run is still queued (owedOwnersStep), as run 2's
//     is where the first repair ran too. An owner held for OpenAI's cyber-policy refusal is left
//     held, as claimFailed leaves it (noStartOfItsOwn): its start is a person's or the controller's.
//
// A second apply finds nothing more to repair: run 2 names the owner, and the start is queued.
func (e *Engine) ownersAcceptanceRepair(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if !record.InWorkflow(issue) {
			continue
		}
		w, err := e.walk(ctx, tx, issue)
		if err != nil {
			return err
		}
		step, ok := ownersAcceptance(w, issue)
		if !ok {
			continue
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			if err != nil {
				return err
			}
			continue
		}
		owner, err := record.OwnerClaim(issue)
		if err != nil {
			continue
		}
		start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
		if err != nil {
			return err
		}
		if start.Run == record.RunOpen && start.Agent != string(owner) {
			if err := e.restartOwnersRun(ctx, tx, issue, w, step, start.Agent); err != nil {
				return err
			}
		}
		run, err := e.store.RoleRun(ctx, tx, owner, issue.Key, claim.RoleArchitect, issue.Generation)
		if err != nil {
			return err
		}
		if run.Claim == nil || run.Claim.State != supervise.StateFailed || run.Claim.HeldForCyberPolicy() {
			continue
		}
		if restart, err := e.restartFailedOwner(ctx, tx, issue); err != nil || restart != ownerRestarted {
			if err != nil {
				return err
			}
			continue
		}
		if owed, ok, err := e.owedOwnersStep(ctx, tx, issue); err != nil {
			return err
		} else if ok {
			if err := e.tellOwedStep(ctx, tx, issue, owed, toldByRepair); err != nil {
				return err
			}
		}
		e.logOnCommit(ctx, repairedFailedLine, "issue", issue.Key, "tree", issue.Tree)
	}
	return nil
}

// restartOwnersRun ends the open run of issue's acceptance, step, which a release before started
// under agent, an architect above the owner, and starts run 2 of it under the owner, whose start
// tells the owner run 2 with the task of the acceptance (startStandingStep, startStep, with the
// resume task: ownersAcceptanceRepair).
func (e *Engine) restartOwnersRun(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, step standing, agent string) error {
	if err := e.startStandingStep(ctx, tx, issue, w, func(at Standing) string { return resumeText(issue, at) }); err != nil {
		return err
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, repairedAgentLine, "issue", issue.Key, "tree", issue.Tree, "agent", agent, "starts", start.Starts)
	return nil
}

// forgetOwnerTold clears whom the owner-step of issue's open step of the owner's reached
// (record.Store.ForgetOwnerStepTold), at the failure of the owner's claim (claimFailed). The
// launch that follows a failure, the daemon's restart (restartFailedOwner) or the operator's
// retry, is then told the step once at its ready, whatever session it resumes: the failed process
// may have died before it read the notice. An issue at no step of its owner's clears nothing; an
// issue out of the workflow clears the mark of the retro after its close where the owner does it
// (ownersRetroAfterClose), both read by the one rule of the owner's step (ownersStepNow).
func (e *Engine) forgetOwnerTold(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, _, step, ok, err := e.ownersStepNow(ctx, tx, issue)
	if err != nil || !ok {
		return err
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	return e.store.ForgetOwnerStepTold(ctx, tx, issue.Key, stepRun(step.place, start.Starts))
}

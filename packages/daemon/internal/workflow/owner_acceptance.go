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

// ownersStep is the step or retro s's task stands at (standingStep), and true, where the issue is
// in the workflow and that place is the owner's to do, judged on the task's own standing and plan
// (record.OwnerStepRuns); false at any other place, at a place another agent does, and out of the
// workflow. Every reader of the owner's step at its task's place reads it: the start of a step
// (startWith, StartStepRecord), the owner's report and merge forward, ownerWork and
// ownersAcceptanceRepair.
func ownersStep(s TaskScope) (standing, bool) {
	if !record.InWorkflow(s.issue) {
		return standing{}, false
	}
	step, ok := standingStep(s)
	if !ok {
		return standing{}, false
	}
	issue := s.issue
	issue.Phase, issue.Hold = s.standing()
	position := step.place.Place
	if step.place.Kind == record.PlaceRetro {
		position = 0
	}
	if _, own := record.OwnerStepRuns(issue, s.walk.Task, s.walk.Stored, s.walk.State, position, step.place.TaskPlace(), s.walk.Steps); !own {
		return standing{}, false
	}
	return step, true
}

// startOwnersStep raises the work role's entry and opens its run under the owner's claim,
// then tells that task without starting a worker. Transitions and promoted starts use the
// same entry writer, so recovery can repeat the task and report the run the start actually made.
func (e *Engine) startOwnersStep(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, told func(Standing) string,
	from phase.Phase, movedBack bool,
) error {
	at, err := e.standingPart(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	_, sent, err := e.enter(ctx, tx, &s, claim.Role(step.role), told(at), from, movedBack, nil)
	if err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, s.issue, step, s.run.Starts(), sent)
}

// tellOwnersStep gives the owner the ordinary task of the run just started.
func (e *Engine) tellOwnersStep(ctx context.Context, tx pgx.Tx, s TaskScope, told func(Standing) string) error {
	issue := s.issue
	step, ok := ownersStep(s)
	if !ok {
		return nil
	}
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	work, err := e.ownerReviewTask(ctx, tx, s, told(at), nil)
	if err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, issue, step, latest.Ref.Starts(), work)
}

// tellOwner queues the owner's step or retro as one owner-step notice: the step's work role
// (empty for the retro), its phase, task, the text the owner is told to work, as its Reason,
// and the run it tells, the step's place and starts,
// the count of starts that began its run (record.Notice.OwnerStep), which the daemon's executor
// holds the notice to, so a notice of a run that ended is never delivered. A later version of the
// plan can change the text of the task's block while the notice waits, so the executor publishes
// the Reason with the text the plan in force gives at the publish in its owners part (WithTaskText,
// the daemon's deliverNotice), as the daemon's send of a held task does. It is the one writer of
// the notice.
func (e *Engine) tellOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, starts int64, task string) error {
	role, at := claim.Role(step.role), step.at
	if step.place.Kind == record.PlaceRetro {
		role, at = "", phase.Retro
	}
	run := step.place.Notice(starts)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.OwnerStepNotice, Role: role, Phase: at,
		Reason: task, OwnerStep: &run})
}

// owedStep is the owner's step or retro an issue owes whose run started and has not ended
// (owedOwnersStep): the step, its open run, the scope that owes it, its open retro (nil for a
// step), and the texts the run keeps that its telling reads (owedTask): the entry's task and the
// text a retro's first telling gave it.
type owedStep struct {
	step  standing
	run   record.Run
	scope TaskScope
	retro *record.RunRetro
	entry string
	given string
}

// owedOwnersStep is the owner's work issue owes now (ownerWork), the owner's step its task stands
// at or its open retro, at the generation that owes it, with the run of it that is open, where no
// owner-step of that run is queued: a queued notice of this run already tells it, and a notice of
// another run suppresses nothing. It reads no task: a reader that tells the step builds it
// (owedTask), and one that tells nothing reads nothing more. read is the owner's work of issue as
// the caller read it in this transaction (ownerWork), nil for none, which it reads then.
//
// The run is read again after the queue is: under READ COMMITTED, the finish of a queued
// owner-step can commit between the two reads, and the run the first read returned then lacks
// the end of its notice that finish wrote, so the owner would be told again at once.
func (e *Engine) owedOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue, read *ownedWork) (owedStep, bool, error) {
	if read == nil {
		work, err := e.ownerWork(ctx, tx, issue)
		if err != nil {
			return owedStep{}, false, err
		}
		read = &work
	}
	if !read.owes {
		return owedStep{}, false, nil
	}
	s, step, retro := read.scope, read.step, read.retro
	isOpen := func(run record.Run) bool {
		return run.Ref.Place() == step.place && run.Ref.Task() == s.taskID
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return owedStep{}, false, err
	}
	open := slices.IndexFunc(runs, isOpen)
	if open < 0 {
		return owedStep{}, false, nil
	}
	starts := runs[open].Ref.Starts()
	if pending, err := e.store.OwnerStepPending(ctx, tx, issue.Key, runs[open].Ref.Notice()); err != nil || pending {
		return owedStep{}, false, err
	}
	if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
		return owedStep{}, false, err
	}
	open = slices.IndexFunc(runs, func(run record.Run) bool { return isOpen(run) && run.Ref.Starts() == starts })
	if open < 0 {
		return owedStep{}, false, nil
	}
	return owedStep{step: step, run: runs[open], scope: s, retro: retro, entry: runs[open].Entry.Task, given: runs[open].Entry.Given}, true, nil
}

// owedTask is the task owed's telling carries, what a resumed agent of the step is told. The retro
// is told again with the text its first telling gave it (handRetroTask, record.RunEntry.Given), and
// composed again (ownerRetroTask) only where its run keeps none; a step whose run keeps its entry's
// task is told that task with the merge forward it waited for (ownerMergeResume), and one whose run
// keeps none is told its resume (resumeTaskOn).
func (e *Engine) owedTask(ctx context.Context, tx pgx.Tx, owed owedStep) (string, error) {
	switch {
	case owed.retro != nil && owed.given != "":
		return owed.given, nil
	case owed.retro != nil:
		return e.ownerRetroTask(ctx, tx, owed.scope, owed.retro)
	case owed.entry != "":
		return e.ownerMergeResume(ctx, tx, owed.scope, owed.entry, nil)
	default:
		return e.resumeTaskOn(ctx, tx, owed.scope, nil)
	}
}

// toldThisSession is whether an owner-step of the run owed names already reached the owner of issue
// as its claim is ready now at launch (record.Run.OwnerTold, read with the run in this transaction,
// which the outbox writes as the listener takes the notice), by the one rule of told (toldNow). A
// delivered notice row is deleted, so the run's row is the one record of it.
func (e *Engine) toldThisSession(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, launch uint64) (bool, error) {
	return toldNow(ctx, tx, e.store, issue, owed.run.OwnerTold, launch)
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

// tellOwedAfterCatchUp tells the owner of issue its step or retro after a catch-up written for
// launch: the catch-up names the work that waits on this architect, and the session of launch may
// never have been given its owner-step. So the step or retro is told again after it where its run
// started and has not ended and no owner-step of that run is still queued (owedOwnersStep), and no
// owner-step of that run reached the session the claim runs in (toldThisSession): a fresh session,
// a launch that does not resume the session told, and the launch the operator's retry makes. It is
// the one rule of every writer of a catch-up: the ready (claimReady) and the hand-over's catch-up
// (CatchUpTheTreesOwed). path names the writer in the log line. read is the owner's work as the
// caller read it (owedOwnersStep), nil for none.
func (e *Engine) tellOwedAfterCatchUp(ctx context.Context, tx pgx.Tx, issue record.Issue, read *ownedWork, launch uint64, path string) error {
	owed, ok, err := e.owedOwnersStep(ctx, tx, issue, read)
	if err != nil || !ok {
		return err
	}
	if told, err := e.toldThisSession(ctx, tx, issue, owed, launch); err != nil || told {
		return err
	}
	return e.tellOwedStep(ctx, tx, issue, owed, path)
}

// ownerToldAgainLine keeps the production reader's existing literal. The issue,
// task, kind, place and run fields distinguish every kind of owner step.
const ownerToldAgainLine = "workflow: the owner of an acceptance that no turn heard is told it again"

// tellOwedStep tells the owner of issue again the step or retro owed names, with the task a resumed
// agent of the step is told (owedTask), through the one writer of the notice (tellOwner), and logs
// it as the fact commits. path names the reader that found the step owed.
func (e *Engine) tellOwedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, path string) error {
	task, err := e.owedTask(ctx, tx, owed)
	if err != nil {
		return err
	}
	if err := e.tellOwner(ctx, tx, issue, owed.step, owed.run.Ref.Starts(), task); err != nil {
		return err
	}
	e.logOnCommit(ctx, ownerToldAgainLine, "issue", issue.Key, "task", owed.step.place.Task, "kind", owed.step.place.Kind,
		"place", owed.step.place.Place, "starts", owed.run.Ref.Starts(), "started", owed.run.StartedAt, "path", path)
	return nil
}

// Each path of the telling again names itself in the log line (tellOwedStep).
const (
	toldByCatchUp     = "the owner's catch-up at its launch"
	toldByTreeCatchUp = "a catch-up that no launch wrote: a hand-over, an adoption or a release of decisions"
	toldByPass        = "the periodic pass over a silent owner"
	toldByBackstop    = "the backstop of the owner's released pod"
	toldByRepair      = "the boot's repair of an owner a release before left failed"
	ownerBackstopLine = "wake: the backstop of an owner's released pod tells it nothing yet; its silence is not past its bound, and the backstop is armed again at its end"
)

// OwnerSilentSince is the moment the owner of run's acceptance has been silent since: the latest
// of lastStep, the owner's last step, the start of the run, and the end of the run's last
// owner-step, told or not (record.Run.NoticeEndedAt). So the owner had the bound to answer
// the run's own notice, and a notice that reached no turn opens a silence of its own. It is the
// one rule of the three readers of an owner's silence: the daemon's sweep, which keys the
// silence's fact on this moment (ownersSilent), the periodic pass's handler (ownerSilent) and the
// owner's backstop (ownerBackstopFired), each of which judges it with OwnerSilentPast.
func OwnerSilentSince(lastStep time.Time, run record.Run) time.Time {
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
// an acceptance that started and has not ended (owedOwnersStep) is told that acceptance again,
// once for each such silence. It decides on the record read inside the fact's own transaction, as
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
	run, err := e.store.RoleRun(ctx, tx, owner, *issue, claim.RoleArchitect)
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
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue, nil)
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
// It acts only where the acceptance is owed (owedOwnersStep): an acceptance that ended, or one
// whose owner-step still waits to go, which wakes the owner itself when the outbox delivers it,
// has nothing for the backstop to do, and an owner woken for nothing would hold its pod open. An
// owed acceptance is told by the silence rule the periodic pass reads (OwnerSilentSince,
// OwnerSilentPast),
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
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue, nil)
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
	run, err := e.store.RoleRun(ctx, tx, released.Token, *issue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if run.Claim != nil {
		nextReminder, lastStep = run.Claim.ActivityNextReminderAt, run.Claim.Step.LastStep()
	}
	if nextReminder.After(now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, nextReminder, "its last report explains its wait")
	}
	since, bound := OwnerSilentSince(lastStep, owed.run), SilenceBound(*issue, e.cfg.WorkerSilence)
	if !OwnerSilentPast(since, bound, now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, since.Add(bound), "its silence is not past its bound")
	}
	if err := e.tellOwedStep(ctx, tx, *issue, owed, toldByBackstop); err != nil {
		return err
	}
	detail := fmt.Sprintf("the backstop armed for %s's architect came due, and its acceptance waits", issue.Key)
	_, err = e.wakeReleased(ctx, tx, issue, released, pods.WakeBackstop, detail)
	return err
}

// armOwnerBackstopAgain arms the backstop of issue's owner again, to come due at due, after a
// fire that told nothing because the owner is not silent yet (ownerBackstopFired); why says
// which.
func (e *Engine) armOwnerBackstopAgain(ctx context.Context, tx pgx.Tx, issue record.Issue, due time.Time, why string) error {
	if err := e.cfg.Pods.ArmPodBackstop(ctx, tx, issue.Key, claim.RoleArchitect, e.now(), due); err != nil {
		return err
	}
	e.logOnCommit(ctx, ownerBackstopLine, "issue", issue.Key, "why", why, "due", due.UTC().Format(time.RFC3339))
	return nil
}

// ownerRestart is what restartFailedOwner did for the owner of an issue's step or retro.
type ownerRestart int

const (
	// ownerLeft is an issue in a tree that lingers, or a read that failed: nothing of its owner's
	// work runs, and nothing starts its owner.
	ownerLeft ownerRestart = iota
	// ownerStopped is an issue whose task was stopped at its owner's step (stoppedAtOwnerStep):
	// that stop is how the architect above a child stops an owner that fails at each start; a
	// root's owner is parked on a person's word, which the controller asks for.
	ownerStopped
	// ownerElsewhere is an issue at no step or retro of its owner's, or out of the workflow: the
	// next phase start of a child starts its failed architect again (reviveArchitect).
	ownerElsewhere
	// ownerRestarted is a start of the owner's claim queued now.
	ownerRestarted
	// ownerStartQueued is a start of the owner's claim that was queued already, which stands for
	// the restart.
	ownerStartQueued
)

// restartFailedOwner starts again the owner of issue (record.OwnerClaim), a child's own architect
// or a root's, whose claim failed while the owner owes issue its step or its retro (ownerWork), and
// answers what it did. It is the one restart of a failed owner: the failure of the claim
// (claimFailed) and the boot's repair of an owner a release before left failed
// (ownersAcceptanceRepair) call it. The owner's owner-step waits for its claim, and nothing else
// starts that claim while the issue waits on the owner, so the daemon starts it again at once, in
// the caller's transaction. The start is the plain one of an issue's own architect
// (childArchitectStart), or for the owner's retro the start that names the run that owes it
// (restartOwnersRetro); a start already queued, of no phase or of the phase the issue stands in
// (architectStartQueued over record.StandsAt), stands for it. It retries the claim with fresh
// budgets (supervise.RequestRetry), in the session it recorded, or a fresh one where no store holds
// it any more. The owner is told its step or retro again when it runs again in a session no
// owner-step of the step's run reached (claimReady's owedOwnersStep and toldThisSession).
//
// No count of restarts stops it: the claim reaches failed only after supervise's own attempts, so
// each restart is one more set of those attempts, and whoever is told of each failure stops an
// owner that fails at each start for a cause that stays: the architect above a child by stopping
// its task (stop_task), which holds the issue, or, where stop_task answers PLAN_NOT_TAKEN, by
// asking a person whether to park the child; the controller a root by asking whether to park it.
// A stopped task, or a park, leaves the issue at no step of its owner's, so a later failure starts
// nothing.
func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
	work, err := e.ownerWork(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	return e.restartFailedOwnerOf(ctx, tx, issue, work)
}

// restartFailedOwnerOf is restartFailedOwner on work, the owner's work of issue as the caller read
// it in this transaction (ownerWork).
func (e *Engine) restartFailedOwnerOf(ctx context.Context, tx pgx.Tx, issue record.Issue, work ownedWork) (ownerRestart, error) {
	retro := work.retro
	if !work.owes {
		if stoppedAtOwnerStep(work.scope) {
			return ownerStopped, nil
		}
		return ownerElsewhere, nil
	}
	if retro == nil {
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return ownerLeft, err
		}
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return ownerElsewhere, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	if architectStartQueued(run, record.StandsAt(issue)) {
		return ownerStartQueued, nil
	}
	if retro != nil {
		if err := e.restartOwnersRetro(ctx, tx, issue, retro); err != nil {
			return ownerLeft, err
		}
		return ownerRestarted, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
		return ownerLeft, err
	}
	e.logOnCommit(ctx, "workflow: the owner of an acceptance whose claim failed starts again", "issue", issue.Key, "tree", issue.Tree)
	return ownerRestarted, nil
}

// ownersStepWords is the step of the owner's that issue stands at, as a worker-died about its owner
// names it (childRestartReason, rootRestartSentence): its retro after its close on a done issue, its
// acceptance in accepting, its retro where the issue stands in the retro or runs the owner's retro
// beside its merge, and its own step at any other step.
func ownersStepWords(issue record.Issue) string {
	switch {
	case issue.Phase == phase.Done:
		return "its retro after its close"
	case issue.Phase == phase.Accepting:
		return "its acceptance"
	case issue.Phase == phase.Retro || slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
		return step.Role == claim.RoleArchitect && step.Place.Kind == record.PlaceRetro
	}):
		return "its retro"
	}
	return "its own step"
}

// ownerStopWords is the sentence of how the owner of issue's step that fails at each start is
// stopped, as a worker-died about it says (childRestartReason, rootRestartSentence), stopper being
// the sentence of what the reader does: on a done issue the retro after its close ends at its bound
// should nobody report it (RetroAfterCloseBound), and no stop_task or park stops it.
func ownerStopWords(issue record.Issue, stopper string) string {
	if issue.Phase == phase.Done {
		return fmt.Sprintf("The retro ends at its bound, %d hours after it started, should nobody report it.", int(RetroAfterCloseBound.Hours()))
	}
	return stopper
}

// childRestartReason is the reason of the worker-died that tells the architect above a child of
// the failure of the child's own architect, by what restartFailedOwner did (claimFailed). Where
// the daemon starts the owner again, or a start of it is queued, the reason names the step the
// owner failed at (ownersStepWords) and says how the architect above stops an owner that fails at
// each start for a cause that stays: stop_task, or, where that answers PLAN_NOT_TAKEN, a person's
// word to park the child, since an architect writes backlog only when a person asked for it; after
// a close, that the retro ends at its bound (ownerStopWords).
func childRestartReason(issue record.Issue, restart ownerRestart) string {
	start := "the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "a start of it is queued already"
	default:
		return fmt.Sprintf("%[1]s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %[1]s's next phase start", issue.Key)
	}
	stop := ownerStopWords(issue, fmt.Sprintf("Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park %s", issue.Key))
	return fmt.Sprintf("%[1]s's own architect failed at %[2]s, which only it is told: %[3]s, and its notices come to you until it runs again. %[4]s",
		issue.Key, ownersStepWords(issue), start, stop)
}

// rootRestartSentence is what the worker-died to the controller adds to the cause of the failure
// of a root's architect (deathReason) where restartFailedOwner started it again or found a start
// queued (claimFailed), and "" where it did neither. It names the step the owner failed at
// (ownersStepWords). stop_task is the architect's, and the controller writes a root's backlog only
// on a person's word, so for an owner of a root that fails at each start for a cause that stays the
// controller asks whether to park the root; after a close, the retro ends at its bound
// (ownerStopWords).
func rootRestartSentence(issue record.Issue, restart ownerRestart) string {
	start := "so the daemon starts it again now"
	switch restart {
	case ownerRestarted:
	case ownerStartQueued:
		start = "and a start of it is queued already"
	default:
		return ""
	}
	stop := ownerStopWords(issue, fmt.Sprintf("Where it fails at each start for a cause that stays, ask whether to park %s.", issue.Key))
	return fmt.Sprintf(" It is the owner of %[1]s's step at %[2]s, which only it is told, %[3]s. %[4]s", issue.Key, ownersStepWords(issue), start, stop)
}

// stoppedAtOwnerStep holds further failure restarts after stop_task.
func stoppedAtOwnerStep(s TaskScope) bool {
	at, hold := s.standing()
	return record.HeldForOf(at, hold, record.HoldTaskStopped) &&
		record.OwnerWorksPlace(s.walk.Steps, s.walk.Place)
}

// Each path of the repair at the boot names itself in its log line (ownersAcceptanceRepair).
const (
	repairedAgentLine  = "workflow: the boot ends an acceptance run a release before started under the architect above, and starts it again under its owner"
	repairedFailedLine = "workflow: the boot starts again the owner a release before left failed at its acceptance"
)

// ownersAcceptanceRepair is the repair, at each boot after its boot fact (intake.DaemonBooted), of
// each acceptance of an owner that a release before this one left with no owner at work
// (intake.OwnersAcceptanceRepair). It reads each issue of the project in the workflow that stands
// at a step of its owner's (ownersStep), outside a lingering tree:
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
//     is where the first repair ran too.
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
		s, err := e.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		step, ok := ownersStep(s)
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
		latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
		if err != nil {
			return err
		}
		if latest.Mark == record.RunOpen && latest.Claim != owner {
			if err := e.restartOwnersRun(ctx, tx, s, step, latest.Claim); err != nil {
				return err
			}
		}
		run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		if run.Claim == nil || run.Claim.State != supervise.StateFailed {
			continue
		}
		if restart, err := e.restartFailedOwner(ctx, tx, issue); err != nil || restart != ownerRestarted {
			if err != nil {
				return err
			}
			continue
		}
		if owed, ok, err := e.owedOwnersStep(ctx, tx, issue, nil); err != nil {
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
// under agent, an architect above the owner, and starts run 2 of it under the owner, telling the
// owner run 2 with the task of the acceptance (ownersAcceptanceRepair).
func (e *Engine) restartOwnersRun(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, agent claim.Token) error {
	issue := s.issue
	if err := e.startStandingStep(ctx, tx, s); err != nil {
		return err
	}
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	if err := e.tellOwner(ctx, tx, issue, step, latest.Ref.Starts(), task); err != nil {
		return err
	}
	e.logOnCommit(ctx, repairedAgentLine, "issue", issue.Key, "tree", issue.Tree, "agent", agent, "starts", latest.Ref.Starts())
	return nil
}

// forgetOwnerTold makes the next launch hear open owner work again, even if it
// resumes the failed process's session. work is the owner's work of issue as its caller read it in
// this transaction (ownerWork).
func (e *Engine) forgetOwnerTold(ctx context.Context, tx pgx.Tx, issue record.Issue, work ownedWork) error {
	if !work.owes {
		return nil
	}
	step := work.step
	latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil || !ran {
		return err
	}
	return e.store.ForgetOwnerStepTold(ctx, tx, latest.Ref)
}

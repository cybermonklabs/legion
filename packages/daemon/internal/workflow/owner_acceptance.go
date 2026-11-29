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
// a parent's return from awaiting_children to its acceptance (ReturnFromChildren).
//
// One notice can reach no turn: it can be dropped, refused at its publish, or delivered to an
// agent that died or lost its session before it read it, and the release of the owner's pod then
// leaves the acceptance waiting with nothing that will tell anyone. So the daemon tells the step
// again, with one owner-step, where no turn of the owner heard it, by four paths, each through one
// writer (tellOwedStep):
//
//   - the owner's catch-up at each ready of its claim, to a session the told mark says was not
//     told (claimReady, toldThisSession): a fresh session, a launch that does not resume the
//     session the last owner-step reached, and the launch the operator's retry makes;
//   - the periodic pass over an owner silent past the bound (ownerSilent), which the daemon's
//     silence sweep mints for an architect idle over an open run of its issue;
//   - the fire of the backstop that the release of the owner's pod arms at its acceptance
//     (ownerBackstopFired), which wakes the owner too;
//   - and the fire of the backstop that the first wake tick after the boot arms for an owner the
//     release before released with none (the daemon's armMissedOwnerBackstops), which then acts
//     as the backstop above.
//
// No path tells while an owner-step of the same run waits to go (owedOwnersStep), and a path that
// finds the owner's last report explaining its wait tells nothing until that report's bound has
// passed (ReportExplainsQuiet). The owner's silence runs from the later of its last step and the
// end of the run's last owner-step, told or not (record.IssueStepRun.NoticeEndedAt), so a notice
// that reached no turn opens a silence of its own.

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

// tellOwnersAcceptance tells the owner of issue its acceptance at the start of the step's run,
// the move into accepting or a parent's return from awaiting_children to it (start): one
// owner-step with the run the start just counted and told(at), the whole task the agent of the
// step would get, composed from where the work stands (standingPart). An issue that stands at
// no acceptance of the owner's tells nothing.
func (e *Engine) tellOwnersAcceptance(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, told func(Standing) string) error {
	step, ok := ownersAcceptance(w, issue)
	if !ok {
		return nil
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, issue, step, start.Starts, told(at))
}

// tellOwner queues the one notice owner-step of step, the owner's acceptance of issue, to the
// owner (record.OwnerStepNotice): the step's role, the phase the issue stands in, task, the text
// the owner is told to work, and the run it tells, the step's place and starts, the count of
// starts that began its run (record.Notice.OwnerStep), which the daemon's executor holds the notice
// to, so a notice of a run that ended is never delivered. It is the one writer of the notice.
func (e *Engine) tellOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, starts int64, task string) error {
	run := stepRun(step.place, starts)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.OwnerStepNotice, Role: claim.Role(step.role), Phase: issue.Phase,
		Reason: task, OwnerStep: &run})
}

// stepRun is the run of place begun by its count of starts, as an owner-step notice names it
// (record.Notice.OwnerStep): what the executor holds the notice to, and what an owner-step still
// queued is read against (record.Store.OwnerStepPending).
func stepRun(place record.StepPlace, starts int64) record.NoticeStep {
	return record.NoticeStep{Task: place.Task, Kind: place.Kind, Place: place.Place, Starts: starts}
}

// owedStep is the owner's acceptance an issue stands in whose run started and has not ended
// (owedOwnersStep): the step, its open run and the task a resumed agent of the step is told.
type owedStep struct {
	step standing
	run  record.IssueStepRun
	task string
}

// owedOwnersStep is the owner's acceptance issue stands in (ownersAcceptance) whose run started at
// the issue's generation and has no end yet, with the task the agent of the step is told when it
// takes the step up again (resumeTaskOn). It answers false where nothing is owed: the issue stands
// at no acceptance of the owner's; the run there has ended, since the owner's sign-off or a move
// ended it; or an owner-step of that run is still queued (record.Store.OwnerStepPending), which
// tells the owner when it publishes, so a second would only repeat it. An owner-step of another
// run holds back nothing: the executor finishes it undelivered when it runs.
func (e *Engine) owedOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (owedStep, bool, error) {
	if !record.InWorkflow(issue) {
		return owedStep{}, false, nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return owedStep{}, false, err
	}
	step, ok := ownersAcceptance(w, issue)
	if !ok {
		return owedStep{}, false, nil
	}
	runs, err := e.store.StepRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return owedStep{}, false, err
	}
	open := slices.IndexFunc(runs, func(run record.IssueStepRun) bool {
		return run.Place == step.place && run.Run == record.RunOpen && run.Generation == issue.Generation
	})
	if open < 0 {
		return owedStep{}, false, nil
	}
	if pending, err := e.store.OwnerStepPending(ctx, tx, issue.Key, stepRun(step.place, runs[open].Starts)); err != nil || pending {
		return owedStep{}, false, err
	}
	task, err := e.resumeTaskOn(ctx, tx, issue, w)
	if err != nil {
		return owedStep{}, false, err
	}
	return owedStep{step: step, run: runs[open], task: task}, true, nil
}

// toldThisSession says whether an owner-step of the run owed names already reached the owner of
// issue as its claim is ready now at launch (record.Store.OwnerStepTold, which the outbox writes
// as the listener takes the notice), by the one rule of told (toldNow). A run no owner-step
// reached is told again too. A delivered notice row is deleted, so the step's row is the one
// record of it.
func (e *Engine) toldThisSession(ctx context.Context, tx pgx.Tx, issue record.Issue, owed owedStep, launch uint64) (bool, error) {
	told, err := e.store.OwnerStepTold(ctx, tx, issue.Key, owed.step.place)
	if err != nil {
		return false, err
	}
	return toldNow(ctx, tx, e.store, issue, told, launch)
}

// toldNow is the one rule of whether a message whose mark is told reached the owner of issue as
// its claim is ready now at launch: published to the session the claim runs in now, whose
// transcript holds the message, at this launch or at an earlier one this launch resumed. The mark
// names the session the listener forwarded to, and a launch only where the claim the outbox read
// ran in that session (the daemon's ownerToldMark). A mark that names a session is decided by that
// session alone: a fresh session, after a loss or in the same launch whose resume of the session
// told failed, was not given the message, and the catch-up tells it again. Only a mark with no
// session, where the claim the outbox read recorded none, is decided by its launch. A mark that
// names nobody reached nobody.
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
	toldByCatchUp     = "the owner's catch-up at its launch"
	toldByPass        = "the periodic pass over a silent owner"
	toldByBackstop    = "the backstop of the owner's released pod"
	toldByRepair      = "the boot's repair of an owner a release before left failed"
	ownerBackstopLine = "wake: the backstop of an owner's released pod tells it nothing yet; its silence is not past its bound, and the backstop is armed again at its end"
)

// OwnerSilenceFrom is the moment an owner's silence over run runs from: the later of lastStep, the
// owner's last step, and the end of the run's last owner-step, told or not
// (record.IssueStepRun.NoticeEndedAt), so a notice that reached no turn opens a silence of its own.
// The daemon's sweep keys the owner's silence on it (ownersSilent), and the handlers below judge
// the bound from it, or from the run's start where that is later.
func OwnerSilenceFrom(lastStep time.Time, run record.IssueStepRun) time.Time {
	if run.NoticeEndedAt.After(lastStep) {
		return run.NoticeEndedAt
	}
	return lastStep
}

// laterOf is the later of a and b.
func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ownerSilent applies one intake.WorkerSilent of an architect's claim (the daemon's
// tellSilentPhaseWorkers mints one for an architect idle past the silence bound since its last
// step, the end of the last owner-step of the open run of its issue and that run's start, keyed on
// that run and that end): the owner of an acceptance that started and has not ended
// (owedOwnersStep) is told that acceptance again, once for each such silence. It decides on the
// record read inside the fact's own transaction, as workerSilent does. The claim is the issue's
// own architect (record.OwnerClaim), the one the notice goes to: up and between turns, in no
// update round, with no step after the one the sweep read and no report of its own session
// explaining its quiet, which leaves the fact unspent as workerSilent leaves it. An owner-step of
// the run still queued tells nothing (owedOwnersStep), and its end starts the next silence. A run
// that started within the bound (SilenceBound over the bound the fact carries), or whose last
// notice ended within it, is another silence than the one the sweep read: that start or that
// notice told the owner, and the silence after it is a later fact's.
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
	if since := laterOf(owed.run.StartedAt, owed.run.NoticeEndedAt); !since.IsZero() && !PastBound(since, SilenceBound(*issue, fact.Bound), now) {
		return intake.Result{}, nil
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
// owed acceptance is told by the silence rule the periodic pass reads (ownerSilent), on the
// owner's claim as the store holds it whole (record.Store.RoleRun: the released claim the pod
// tables read carries no report and no step): where the owner's last report explains its wait,
// nothing is told and the backstop is armed again at the end of that wait, the report's next
// reminder; where the owner's silence (OwnerSilenceFrom), or the start of the acceptance's run if
// later, is within the bound (WorkerSilence, SilenceBound), nothing is told and the backstop is
// armed again where that bound ends. Otherwise
// the owner is silent: the backstop queues one owner-step and the wake of the owner's claim
// (wakeReleased), whose start brings it back with the task that says why.
func (e *Engine) ownerBackstopFired(ctx context.Context, tx pgx.Tx, issue *record.Issue, released supervise.Claim) error {
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue)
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
	run, err := e.store.RoleRun(ctx, tx, released.Token, issue.Key, claim.RoleArchitect, issue.Generation)
	if err != nil {
		return err
	}
	if run.Claim != nil {
		nextReminder, lastStep = run.Claim.ActivityNextReminderAt, run.Claim.Step.LastStep()
	}
	if nextReminder.After(now) {
		return e.armOwnerBackstopAgain(ctx, tx, *issue, nextReminder, "its last report explains its wait")
	}
	since := laterOf(OwnerSilenceFrom(lastStep, owed.run), owed.run.StartedAt)
	if bound := SilenceBound(*issue, e.cfg.WorkerSilence); bound > 0 && !since.IsZero() && !PastBound(since, bound, now) {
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

// restartFailedOwner starts again issue's own architect, a child's, whose claim failed while
// issue stands at its acceptance, and answers the reason of the worker-died that tells the
// architect above of the failure (claimFailed). Only that architect is the owner of the step
// (record.OwnerClaim), and its owner-step waits for its claim, so the daemon starts it again at
// once, in the transaction that records the failure, rather than at a phase start, which does not
// come while the child waits in accepting. The start is the plain one a phase start queues
// (childArchitectStart), which a start already queued stands for (architectStartQueued); the
// start retries the claim with fresh budgets (supervise.RequestRetry), in the session it
// recorded, or a fresh one where no store holds it any more. The owner is told its acceptance
// again when it runs again in a session no owner-step of the step's run reached (claimReady's
// owedOwnersStep and toldThisSession).
//
// No count of restarts stops it: the claim reaches failed only after supervise's own attempts,
// so each restart is one more set of those attempts, and the architect above, told each time,
// stops a failing owner by stopping its task (stop_task), which holds the issue, or, where the
// issue's experiment's group runs the project's default steps and stop_task answers
// PLAN_NOT_TAKEN, by its status write backlog, which takes the issue out of the workflow. Either
// leaves the issue at no acceptance, so a later failure starts nothing. Anywhere else the child's
// next phase start brings the claim back (reviveArchitect), as the reason says.
func (e *Engine) restartFailedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	next := fmt.Sprintf("%s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %s's next phase start",
		issue.Key, issue.Key)
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	if _, ok := ownersAcceptance(w, issue); !ok {
		return next, nil
	}
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child {
		return next, err
	}
	if architectStartQueued(run, issue.Phase) {
		return fmt.Sprintf("%s's own architect failed at its acceptance, which only it is told: a start of it is queued already, and its notices come to you until it runs again",
			issue.Key), nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
		return "", err
	}
	e.logOnCommit(ctx, "workflow: a child's own architect that failed at its acceptance starts again", "issue", issue.Key, "tree", issue.Tree)
	return fmt.Sprintf("%s's own architect failed at its acceptance, which only it is told: the daemon starts it again now, and its notices come to you until it runs again. "+
		"To stop it, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, move %s to backlog", issue.Key, issue.Key), nil
}

// restartFailedRootOwner starts again the architect of issue, a tree's root, whose claim failed
// while the root stands at its own acceptance, and answers whether it did (claimFailed). That
// architect is the owner of the root's acceptance (record.OwnerClaim), as a child's own architect
// is of the child's (restartFailedOwner), and nothing else starts it while the root waits in
// accepting: the start is at once, each time, with no count, and the controller, told of each
// failure, stops a failing owner by stopping the root's task or moving it to backlog, which leaves
// the root at no acceptance. The start is the plain one (childArchitectStart), which a start
// already queued stands for; the root's catch-up at its ready tells it the acceptance again where
// no owner-step of the run reached that session (claimReady). A root that is out of the workflow,
// or stands at no acceptance of its owner's, starts nothing.
func (e *Engine) restartFailedRootOwner(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if !record.InWorkflow(issue) {
		return false, nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if _, ok := ownersAcceptance(w, issue); !ok {
		return false, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return false, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue.Key, claim.RoleArchitect, issue.Generation)
	if err != nil {
		return false, err
	}
	if !architectStartQueued(run, issue.Phase) {
		if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: a root's own architect that failed at its acceptance starts again", "issue", issue.Key)
	return true, nil
}

// stoppedAtAcceptance is whether issue's task was stopped at its acceptance (stop_task), which is
// how the architect above, or the controller for a root, stops an owner that fails at each start:
// a later failure of the owner's claim starts nothing.
func stoppedAtAcceptance(issue record.Issue) bool {
	hold := issue.Hold
	return hold != nil && hold.Reason == record.HoldTaskStopped && hold.From == phase.Accepting
}

// Each path of the repair at the boot names itself in its log line (ownersAcceptanceRepair).
const (
	repairedAgentLine  = "workflow: the boot ends an acceptance run a release before started under the architect above, and starts it again under its owner"
	repairedFailedLine = "workflow: the boot starts again the owner a release before left failed at its acceptance"
)

// ownersAcceptanceRepair is the repair, at the first wake tick after the boot, of each acceptance
// of an owner that a release before this one left with no owner at work
// (intake.OwnersAcceptanceRepair). It reads each issue of the project in the workflow that stands
// at its owner's acceptance (ownersAcceptance), outside a lingering tree, with that acceptance's
// run open:
//
//   - A run whose stored agent is not the owner (record.OwnerClaim): the release before started it
//     under the architect above the issue (its acceptingAgent). That run ends stopped, and run 2
//     of the acceptance starts under the owner (startStandingStep, whose start ends the run its
//     place held), so Dispatch keeps run 1 with the agent it named and its end, and run 2 names the
//     owner. The owner is told run 2 as one owner-step, with the task of the acceptance
//     (resumeTaskOn). The record is never rewritten in place.
//   - An owner whose claim failed with no start of it queued (architectStartQueued): the release
//     before told the architect above of the failure and started nothing at the acceptance. One
//     start of the claim is queued (childArchitectStart), as the failure of this release queues
//     (restartFailedOwner, restartFailedRootOwner), and the owner is told its acceptance once
//     (tellOwedStep), unless an owner-step of the run is still queued (owedOwnersStep).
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
		if start.Run != record.RunOpen {
			continue
		}
		if start.Agent != string(owner) {
			if err := e.restartOwnersRun(ctx, tx, issue, w, step, start.Agent); err != nil {
				return err
			}
			continue
		}
		run, err := e.store.RoleRun(ctx, tx, owner, issue.Key, claim.RoleArchitect, issue.Generation)
		if err != nil {
			return err
		}
		if run.Claim == nil || run.Claim.State != supervise.StateFailed || architectStartQueued(run, issue.Phase) {
			continue
		}
		if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
			return err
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
// under agent, an architect above the owner, and starts run 2 of it under the owner, telling the
// owner run 2 with the task of the acceptance (ownersAcceptanceRepair).
func (e *Engine) restartOwnersRun(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, step standing, agent string) error {
	if err := e.startStandingStep(ctx, tx, issue, w); err != nil {
		return err
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	task, err := e.resumeTaskOn(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	if err := e.tellOwner(ctx, tx, issue, step, start.Starts, task); err != nil {
		return err
	}
	e.logOnCommit(ctx, repairedAgentLine, "issue", issue.Key, "tree", issue.Tree, "agent", agent, "starts", start.Starts)
	return nil
}

// forgetOwnerTold clears whom the owner-step of issue's open acceptance reached
// (record.Store.ForgetOwnerStepTold), at the failure of the owner's claim (claimFailed). The
// launch that follows a failure, the daemon's restart (restartFailedOwner) or the operator's
// retry, is then told the acceptance once at its ready, whatever session it resumes: the failed
// process may have died before it read the notice. An issue at no acceptance of its owner's clears
// nothing.
func (e *Engine) forgetOwnerTold(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if issue.Phase != phase.Accepting {
		return nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	step, ok := ownersAcceptance(w, issue)
	if !ok {
		return nil
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil {
		return err
	}
	return e.store.ForgetOwnerStepTold(ctx, tx, issue.Key, stepRun(step.place, start.Starts))
}

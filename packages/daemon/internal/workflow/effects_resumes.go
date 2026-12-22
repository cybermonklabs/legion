package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// restart starts the phase worker of a phase entry the issue never left: the architect's or the
// operator's retry of a held phase, which puts the issue back in the phase its worker's claim
// failed in, with a task of its own that names the retry's reason. It hands the role the entry
// that run already names, raising none, because the entry is the one the worker is still on: a
// claim whose task went unconfirmed keeps it (the outbox delivers no second copy of a task its
// claim still works), and a completion of it would otherwise be refused for an entry nothing
// ever delivered, for good.
// Carrying the run's own number rather than nothing keeps the fence live for a worker the retry
// does start afresh: its start names that entry, so a later entry of the same phase still refuses
// this one's completion. A retry told not to resume the claim's recorded session passes that on,
// freshSession, and only the operator's `legion claims retry --fresh-session` does
// (record.SuperviseRequest's FreshSession).
//
// The start is marked a resend (record.SuperviseRequest.ResendEntry), because it hands the role
// the work of the entry its run already names: a claim that confirmed that entry's last task and
// whose turn then ended holds that entry as its given one and no pending delivery, so the entry
// test alone would decline the retry's task and relaunch the worker with no prompt
// (supervise.Machine.queue). Its task is told as start's is, from the standing it reads only for
// a worker it starts.
//
// The retry's task is written on the run of that entry first, as the task the role was given for
// that entry, as it was composed (record.RunEntry.Given, record.Store.GiveRunTask), beside the
// text the entry was raised with, which it leaves as the transition wrote it, or empty where a
// generation's clear emptied it (record.RunEntry.Task): that text is what a claim behind the
// entry is sent again (sendOwedEntry), and the reviewer's round reads it (namingTheReviewRound,
// reviewedCommitStays). The given task keeps the retry's task on the record once the outbox row
// and the claim's pending delivery that carried it are gone, so the admission pass's stop of a
// parent whose start has not reached its worker, or whose worker is in the middle of its phase,
// holds it, after the turn that took it has ended too (entryWork, StopForChildren). The start
// sends it decorated: with the base-merge sentence where the issue is a parent in testing
// (withBaseMergeRun) and, for the reviewer, the round's sentences the queue adds (queuedRow). So a
// held start keeps neither, and the return decorates it once. The entry is the one the run of the
// role's step where the task stands raised (entryRunIn); a role whose runs raised none there hands
// no entry, and no run keeps the retry's task.
//
// restart sends the held task's work again, using the pull request already read for its retry. A
// step whose role or model the deployment no longer defines is sent nothing again: its retry is
// handed to the workflow core, which refuses it (handLostStart).
func (e *Engine) restart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, pull taskPull, told func(Standing) string, freshSession bool) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	if lost, err := e.handLostStart(ctx, tx, s, role, s.workPhase(), pull); err != nil || lost {
		return err
	}
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if pull, err = e.readTaskPull(ctx, tx, s, pull); err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, rows, pull)
	if err != nil {
		return err
	}
	work := told(at)
	entry, err := e.entryRunOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	if entry.Entry.Entry != 0 {
		if err := e.store.GiveRunTask(ctx, tx, entry.Ref, work, pull.snapshot()); err != nil {
			return err
		}
	}
	sent, err := e.withBaseMergeRun(ctx, tx, issue, s.workPhase(), work)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, s, role, sent, entry.Entry.Entry, startMarks{resend: true, freshSession: freshSession})
}

// handLostStart hands the start of role's step on s to the workflow core where the deployment no
// longer defines that step's role or model (Walk.lostWork), and answers whether the step is lost.
// Every door that sends a step's work again comes here first: a retry of a held step (restart),
// the boot's or a project resume's start of a queued owner (startQueuedOwners), the silence repair
// (repairSilence), the ready of a launched claim (readyWorkerTask), admission's send of an owed
// entry (SendOwedEntry), the core's resend of an entry (SendOwedEntryOfStep), the boot's relaunch
// of a claim (HandLostLaunch), the failure of a claim (claimFailed) and the version that ends a
// hold for a plan's unrecorded needs (startDeferredSteps). The start is handed as every
// start the core did not owe is (start, handOff): its settle ends the step's open run, and the
// core's door refuses the start (StartHandedStep, refuseLostStart), so no agent launches, the
// start stays owed, the controller is told once and nothing is held. A start the core already owes
// refused (CoreEvents.Refused) was told once already, and is handed nothing again. from is the
// phase the start names as the one its step left (record.WaitedStart.StepWaitFrom), and pull the
// pull request the caller read for it, the zero one where it read none.
func (e *Engine) handLostStart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, from phase.Phase, pull taskPull) (bool, error) {
	if _, _, lost := s.walk.lostWork(s.walk.Place, e.cfg.Deployment); !lost {
		return false, nil
	}
	refused, err := e.coreEvents.Refused(ctx, tx, s.issue.Key, s.walk.Task, s.walk.Place)
	if err != nil || refused {
		return true, err
	}
	return true, e.start(ctx, tx, s, role, record.WaitedStart{StepWaitFrom: from}, pull)
}

// HandLostLaunch hands the start of the step token's claim of issue's role works to the workflow
// core where the deployment no longer defines that step's role or model (handLostStart), and
// answers whether it did. The daemon's boot relaunch of an unfinished launch or of a recorded
// death asks it before it launches, and launches nothing where it answers true, so a relaunch of a
// lost role fails into no hold and one of a lost model does not start, whether the boot's own fact
// (startQueuedOwners) or this comes first: the second finds the start refused already
// (CoreEvents.Refused) and hands nothing again. It hands nothing where the failure of the same
// claim would hand nothing either (claimFailed): an issue the record does not hold, one out of
// the workflow or held, a member of a tree that lingers (record.TreeLingers), a role that works
// none of its issue's steps, and a claim that is not the worker on the step of its role
// (claimWorksOn). It runs in a fact's transaction (OpenFact), whose settle hands the start to the
// core.
func (e *Engine) HandLostLaunch(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, token claim.Token) (bool, error) {
	stood, err := e.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil || record.OutOfWorkflow(stood.Status) {
		return false, err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, stood.Tree); err != nil || lingers {
		return false, err
	}
	s, err := e.scopeOfRole(ctx, tx, *stood, role, token)
	if err != nil {
		return false, err
	}
	if s.at() == phase.Held || !slices.Contains(s.issue.RolesAt(s.standsAt()), role) {
		return false, nil
	}
	if works, err := e.claimWorksOn(ctx, tx, s, role, token); err != nil || !works {
		return false, err
	}
	return e.handLostStart(ctx, tx, s.of(role), role, s.workPhase(), taskPull{})
}

// SendOwedEntry sends role the work of the entry its run stands on, at that entry, for a claim
// that is behind it. run is that run, read by the caller: the admission pass weighs the claim
// against the entry of the open run of the role's step and hands it here, so the run the rule was
// weighed against is the run whose work is sent (admit's owedEntryRoles).
//
// The run's entry task is that work (record.RunEntry.Task): the text the transition composed and
// wrote on the run in the same transaction as the number it raised (enter), so it is sent as it
// stands, but for its working copy line, which every send of a worker's task writes again for the
// repository the process it goes to works (WorkingCopyAtSend).
//
// A run carrying no task is sent the phase's resume task instead (ResumeTask), which says to carry
// the work on rather than beginning it. Two runs are in that state: one the upgrade to the entry
// left with no task, since the release before it recorded none, and one a re-admission reset
// (Engine.ClearGeneration). The reviewer's resume task names its round from the reviewer's row
// where the task stands and the run's entry (namingTheReviewRound).
//
// It is exported for admission, which repairs a slot whose worker has no task with it
// (resumeSlottedWorkers) and sweeps the claims left behind their role's entry: every other way
// back into a phase is a transition with a task of its own. Its start carries no mark, which is
// what a sweep's and a ready's start carry; a door that marks its start calls sendOwedEntry. The
// worker another role's open merge holds is held with the work (holdSentWorker), as a worker a
// move starts is; the ready of a launch holds it itself and sends through sendOwedEntry. A claim of
// a step whose role or model the deployment no longer defines is sent nothing, so the sweep
// launches no agent of a lost role: the step's start is handed to the workflow core, which refuses
// it (handLostStart).
func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run) error {
	if lost, err := e.handLostStart(ctx, tx, s.of(role), role, s.workPhase(), taskPull{}); err != nil || lost {
		return err
	}
	if err := e.sendOwedEntry(ctx, tx, s, role, run, nil, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, role, run.Claim, nil)
}

// sendOwedEntry is the send SendOwedEntry makes before its hold, and the one the ready of a launch
// (readyWorkerTask), which holds the worker itself, the builder of the boot's or project's resume
// by rule (resume.go's startQueuedOwner) and the silence repair (silence.go's repairSilence) share,
// with the marks of the door the start comes through (startMarks). A mark names that door and not
// the task's text, so what a claim behind its entry is sent is composed in one place however the
// start is made, and a resume by rule of a queued owner tells the outbox whose
// launch budget is at risk. run is the run whose entry the claim is behind. rows is the issue's
// phases rows where the caller read them in this fact (the ready's), nil for none, which the resume
// task of a run that stores no task is composed from (resumeTaskFrom), so the ready reads the rows
// once.
//
// Every start it writes is a re-assertion (startMarks.reasserts), whichever door it came
// through: the admission pass's sweep of the claims behind their entry, on every pass and on the
// sweep of its own each minute, its repair of a slot whose worker has no task, readyWorkerTask,
// the boot's resume by rule and the silence repair. Each of them sends work the record already
// owes the role — the entry and its task were written by the fact that raised the number, and
// that fact marked the issue moved where it wrote them (enter's two callers, start and
// StartPromotedWorker, both come through started as news of the issue) — so the movement is the
// fact that created the entry and not each delivery of it. R3 counts the daemon's own
// re-assertions as no movement (dispatch://INFRA-2560), and these must be among them: the minute
// sweep alone would otherwise reset a stuck tree's quiet time sixty times an hour, and the
// measure would never reach the bound on the stop it most needs to see. It is set here, once,
// rather than by each door, so no door can send an owed entry as news.
//
// Where the start begins its worker's working copy is started's one rule, which no door names:
// the branch of a next change until the start there has run in the generation.
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run,
	rows []record.PhaseRow, marks startMarks) error {
	marks.roundNamed = run.Entry.Task != ""
	marks.reasserts = true
	work := run.Entry.Task
	if work == "" {
		var err error
		// The resume task is composed for the role's own step, a later step of a join among them
		// (TaskScope.of).
		if work, err = e.resumeTaskFrom(ctx, tx, s.of(role), rows); err != nil {
			return err
		}
		// The resume task of the reviewer, and of a review step of a role of the deployment or of
		// the plan, names its round at the phase the task stands at, reviewing where the reviewer's
		// step runs at a join (TaskScope.reviewOpen).
		if NamesTheRound(role) {
			at := s.at()
			if s.reviewOpen() {
				at = phase.Reviewing
			}
			if rows == nil {
				if rows, err = e.store.Phases(ctx, tx, s.issue.Key); err != nil {
					return err
				}
			}
			row := phaseRowIn(rows, s.issue, s.walk, role)
			if !e.keepsOneCommit(s.walk, role) {
				row, err = reviewHistoryRow(ctx, tx, e.store, s.issue, s.walk.Task, row, []record.Run{run})
				if err != nil {
					return err
				}
			}
			row = reviewRunRow(row, run)
			other, err := otherReviewForRound(ctx, tx, e.store, s.issue, at, s.plan, rows, row)
			if err != nil {
				return err
			}
			work, marks.roundNamed = namingReviewRun(work, role, at, s.plan, row, run, other), true
		}
	}
	return e.started(ctx, tx, s, role, work, run.Entry.Entry, marks)
}

package workflow

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// releaseHeldRoot takes a todo written on a held root whose tree does not linger: the one status
// a person's move in the Dispatch dashboard, the controller's set_status and an operator's
// `legion issue status` all reach the record as (R7). The hold is cleared, the issue returns to the
// phase the hold came from and that phase's role is started with its task, which is the effect
// of the architect's retry_or_escalate with retry. Nothing else moves: no new generation, no
// reset of the rounds, no new pod, and no change of place in the admission line.
//
// The todo is a person's re-admission of the root all the same, a retry of its own however often
// the root was held and moved back to todo in its generation: every start of the root it produces
// names it, by the todo's sequence in the root's Dispatch event log (withReadmission,
// record.Readmission), so each claim those starts reach starts the hour of its failed launches over
// once for it and launches without waiting that hour out. That is each
// start this writes, and each start it leaves to a later fact, whose wait keeps the re-admission:
// the return out of awaiting_children of a root whose open children hold the retried phase
// (record.ChildrenWait.Readmission), a step that waits for its agent (record.WaitedStart), and the
// first step of a stopped task left waiting at no act, which admission or a need's completion
// starts (waitAtNoAct, startReady).
//
// The observation is taken into the value the retry writes (observedIssue), so the one row this
// transaction writes for the issue carries both: the recorded status kept, which stops
// admission — running after this handler — at its sequence fence so it never writes
// `status: todo` over the release, and the phase the hold came from.
//
// The Dispatch status of the phase the issue ends in is queued whatever path it ended on
// (retryPhase answers that phase), as a phase transition queues it, so the board shows the phase
// the issue works and a later todo on the same issue is a status change again. It is enqueued
// here rather than through Engine.status, which writes nothing when the record's own status
// already holds the status asked for: a hold changes no status, so the record still reads the
// status of the phase it was held from — in_progress, testing, needs_review — while Dispatch
// reads todo, and the write the board needs is the one Engine.status would drop.
// correctStatuses bypasses Engine.status for this same trap.
//
// Where the release's own path moved the issue — a standing red that sends it back to
// implementing, a review round that settles — that move queued a row of its own through
// Engine.status, and that row is harmless beside this one: it is keyed on the status the record
// held rather than on the todo Dispatch shows (record.StatusWrite.ObservedStatus), so the
// executor finishes it without a write (the daemon's outbox status), and where the status it
// would have written is the one the record already held it was dropped at the queue and there is
// no row at all. The row this line queues names the todo, so it is the one that writes.
//
// A hold of the root's plan (planHold) is not a failure a retry answers. A todo on a root held for
// its stopped task ends the stop: a task whose work ran starts again at its first step
// (startAtFirstStep), and a task stopped before its first step went out waits for that step again
// (waitForFirstStep). Where a step of that task names a role the deployment no longer defines,
// the stop stands instead and the owner is told again (keepLostStop). A todo on a root held before
// its retro (record.HoldForChildren) leaves the hold, since the retro starts by itself once nothing
// holds the root, keeps the observation, and logs why. It queues the status the record keeps, the
// last step's, over the todo, with the reason the hold still stands posted beside it
// (heldParentWait's reason), so the person who set the todo reads why the board went back, as the
// release of any other hold queues the status of the phase it ends in: every later status write of
// the issue is keyed on the record's status (Engine.status), the retro's that ends the hold among
// them (StartHeldRetro), and finds the board at it only once this row has put it back.
//
// A todo on a root held before its task's first act went out, from admitted or from no phase the
// record knows (record.PlanTask.HoldOriginUnknown), ends the hold into the wait for that act, as a
// task stopped there waits (retryPhase, waitAtNoAct): nothing ran to start again, the todo's
// re-admission waits on the task for its first step, and admitted has no status to queue.
//
// While a task of the root verifies (CoreEvents.TaskVerifies: the root's own state is verifying,
// and the task its verifying stands over reads verifying), the todo releases no stopped task. The
// owner's stop of a task then is refused (stopWhileVerifyingRefusal), so such a hold stands only on
// rows a release before took that stop on. A restart (startAtFirstStep) would start the task at the
// generation whose work merged, and a task put back into its wait at no act (waitForFirstStep) moves
// the root's own state out of verifying, after which a later start does the same. The stop stands,
// the observation is kept (putScope), and the status the record keeps goes back over the todo with
// why (stoppedWhileVerifying), as the todo on a root held for its children is answered. The hold
// does not end when the verifying would: the close's read and the judge of a next change move no
// root held so (closeChecksRead and startChangeIfDue read the phase verifying). The other caller of
// startAtFirstStep, the end of a stop a version makes (afterVersion), returns before it while a task
// verifies, so every start of a task passes the one guard that startReady holds too.
//
// A root whose plan holds several tasks is held where no task runs and one is held or stopped
// (issuePhaseOfTasks), so its hold is that of its held and stopped tasks together. The todo names
// no task, so each is released in task id order on its scope, by the rule above, as the one task
// of a plan of one is released. Each scope holds the observed issue; after the first release it
// is read again from the record the preceding release wrote, with the observation (scopeAgain),
// since every path above writes the issue (putScope). Where no task of its plan stands held, the
// hold is the root's own, read on the task that stands where it stands (standingScopeOn), on the
// one read of the plan its tasks' scopes were read on (scopesOn).
// The status queued for the tasks retried is that of the phase the root then stands in: the one the
// retry answers where it retried one task, and the record's (phaseNow) where it retried several.
func (e *Engine) releaseHeldRoot(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	ctx = withReadmission(ctx, record.Readmission{Issue: issue.Key, Seq: fact.Seq})
	released, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, released.Key, released.Generation)
	if err != nil {
		return err
	}
	if sinks, held := record.SinksHold(released, stored); held {
		// A root held for its plan's unrecorded needs keeps that hold: no task of such a
		// plan merges, nothing of it starts again here, and the one thing that ends it is the
		// version its architect registers (record.PlanSinksWords). The observation is kept, as a
		// todo on a root held before its retro keeps it, and the record's own status goes back over
		// the todo with those words beside it, so the person who set it reads why the board went
		// back. No task of such a plan stands held, so its scope is none of theirs: the release
		// below would read the task that merges, which the plan has not got.
		if err := e.WriteIssue(ctx, tx, released); err != nil {
			return err
		}
		e.logOnCommit(ctx, planSinksTodoLine, "issue", released.Key, "generation", released.Generation,
			"version", stored.Version.Version, "sinks", sinks)
		return e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status,
			record.PlanSinksWords(released.Key, stored, sinks)))
	}
	var holds []TaskScope
	for _, s := range scopesOn(released, stored) {
		if standsHeld(s) {
			holds = append(holds, s)
		}
	}
	if len(holds) == 0 {
		s := noPlanScope(released)
		if stored != nil {
			if s, err = standingScopeOn(released, stored); err != nil {
				return err
			}
		}
		holds = []TaskScope{s}
	}
	verifies := false
	if released.OwnState == record.IssueVerifying {
		if verifies, err = e.coreEvents.TaskVerifies(ctx, tx, released.Key); err != nil {
			return err
		}
	}
	var ended phase.Phase
	var kept []string
	retried := 0
	for i, s := range holds {
		if i > 0 {
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return err
			}
			if !standsHeld(s) {
				continue
			}
		}
		w := s.walk
		switch {
		case !planHold(s) && w.Stored && !w.Place.Started():
			// A task held before its first act went out has nothing of it to start again: it goes
			// back into the wait for that act, as a task stopped there does (retryPhase, waitAtNoAct),
			// and admitted, where its issue then stands, has no status of its own to write over the
			// todo. A hold whose origin is unknown ends so too, and recovers none.
			if _, err := e.retryPhase(ctx, tx, s, releaseReason, false, ""); err != nil {
				return err
			}
		case !planHold(s):
			// A hold changes no status, so the copy the retry writes reads the status of the phase
			// the hold is from, as a release's does (above): the one status write of the release is
			// the row below, keyed on the todo Dispatch shows, and the retry's write of the issue
			// queues none of its own keyed on a status a promotion wrote over the hold.
			if status := PhaseStatus(s.standsAt()); status != "" {
				s.issue.Status = status
			}
			if ended, err = e.retryPhase(ctx, tx, s, releaseReason, false, ""); err != nil {
				return err
			}
			retried++
		case s.heldFor(record.HoldForChildren):
			wait, err := e.heldParentWaitOf(ctx, tx, s.issue, s.placedAt())
			if err != nil {
				return err
			}
			e.logOnCommit(ctx, "workflow: a todo leaves the hold of a root that waits before its retro; its retro starts once nothing holds it",
				"issue", issue.Key, "hold", wait.held.code, "holding", wait.held.names)
			if _, err := e.putScope(ctx, tx, &s); err != nil {
				return err
			}
			if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status, wait.reason())); err != nil {
				return err
			}
		default:
			lost, isLost := w.lostFrom(1, e.cfg.Deployment)
			switch {
			case verifies:
				err = e.keepStopWhileVerifying(ctx, tx, s)
				kept = append(kept, w.Task)
			case isLost:
				err = e.keepLostStop(ctx, tx, s, lost, fact)
			case !w.Place.Started():
				err = e.waitForFirstStep(ctx, tx, s, restartReason)
			default:
				err = e.startAtFirstStep(ctx, tx, s, restartReason)
			}
			if err != nil {
				return err
			}
		}
	}
	if len(kept) > 0 {
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status, stoppedWhileVerifying(issue.Key, kept))); err != nil {
			return err
		}
	}
	switch {
	case retried == 0:
		return nil
	case retried > 1:
		if ended, err = e.phaseNow(ctx, tx, released); err != nil {
			return err
		}
	}
	return e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(PhaseStatus(ended), fact.Status, ""))
}

// keepStopWhileVerifying answers a todo on a root held for s's stopped task while a task of the
// root verifies (releaseHeldRoot): the stop stands, the observation is kept (putScope), and one log
// line says why.
func (e *Engine) keepStopWhileVerifying(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	e.logOnCommit(ctx, "workflow: a todo leaves a task stopped while a task of its issue verifies", "issue", s.issue.Key, "tree", s.issue.Tree,
		"task", s.walk.Task)
	_, err := e.putScope(ctx, tx, &s)
	return err
}

// stoppedWhileVerifying is the reason the todo on the root keyed key, held for the stop of tasks
// while a task of it verifies, writes back with the status the record keeps (releaseHeldRoot).
func stoppedWhileVerifying(key string, tasks []string) string {
	subject := "task " + tasks[0] + " of " + key + " stays"
	if len(tasks) > 1 {
		subject = "tasks " + strings.Join(tasks, ", ") + " of " + key + " stay"
	}
	return fmt.Sprintf("%s stopped: the merged work of %s verifies, and no task of it starts at the generation whose work merged", subject, key)
}

// releaseReason is the daemon's own reason for that release, which the restarted role's task and
// the log line of the release both carry: it names the status write that made it, since no caller
// of the status route names a reason of its own (R7).
const releaseReason = "the issue was set to todo while its phase was held"

// operatorRetryReason is the reason of the operator's retry of a phase (restartPhase), which the
// restarted role's task and the log line of the retry carry.
const operatorRetryReason = "the operator retried this phase's worker"

// restartReason is the daemon's own reason for a todo's end of a stopped task's stop, which the task
// of its first step's worker and the log line of the restart carry, for the same reason, and the log
// line of a task stopped before its first step that waits for that step again.
const restartReason = "the issue was set to todo while its task was stopped"

// retryOrEscalate is the architect's decision on a held issue: a retry restores the phase the
// hold is from and starts its role again (retryPhase), and an escalation records the reason
// `escalated` and tells the controller (escalateHold). A hold its plan holds the issue in, a
// stopped task or a parent held for its children, is neither one's to release, and both are
// refused (planHoldRefusal) with nothing changed. The decision is of one held task (heldScope),
// read on its scope with the stored issue, whatever the plan's count of tasks: the task it
// names, else the one held task of the run. A decision that names no task while two or more are
// held is refused TASK_REQUIRED, and one that names a task that does not stand held, as no task of
// a run with no plan rows does, is refused TASK_NOT_AT_PHASE, each changing nothing. A decision
// where no task stands held changes nothing.
func (e *Engine) retryOrEscalate(ctx context.Context, tx pgx.Tx, fact intake.RetryOrEscalate) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.heldScope(ctx, tx, *issue, fact.Task)
	if err != nil || refusal != nil || !standsHeld(s) {
		return intake.Result{Refusal: refusal}, err
	}
	if refusal, err := e.planHoldRefusal(ctx, tx, s); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	switch fact.Decision {
	case intake.EscalateDecision:
		return intake.Result{}, e.escalateHold(ctx, tx, s, fact.Reason)
	case intake.RetryDecision:
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
		// The role the hold is from is the role of the step that works the held task there
		// (heldStepRole), read once: the refusal compares the claim of that role's step, and
		// retryHold starts that role again.
		role, err := heldStepRole(ctx, e.store, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
		if refusal, err := e.stepMovedRefusal(ctx, tx, s, role, fact.Claim); err != nil || refusal != nil {
			return intake.Result{Refusal: refusal}, err
		}
		return intake.Result{}, e.retryHold(ctx, tx, s, role, fact)
	default:
		return intake.Result{}, nil
	}
}

// escalateHold records the owner's escalation of the hold of s's task, why being its own words.
// The hold is recorded on the task (holdTask, which writes its reason), so its hold reads as
// escalated and the issue is written where its tasks put it (putScope): the controller reads holds
// from the record at every start, so an escalation made while none ran still reaches it. The held
// notice names the task and its step where the plan holds several (heldSummary).
func (e *Engine) escalateHold(ctx context.Context, tx pgx.Tx, s TaskScope, why string) error {
	from := s.placedAt()
	if s.walk.State == record.TaskHeld {
		if err := e.holdTask(ctx, tx, &s, record.HoldEscalated); err != nil {
			return err
		}
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	// The escalation is a line of its own once the fact commits, as the hold's beginning is
	// (claimFailed): it is the moment the hold became the controller's to act on. The role is
	// the held phase's, as the held notice names it (heldNoticeOf).
	held, err := heldNoticeOf(ctx, e.store, tx, s)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, phaseHeldLine, "issue", s.issue.Key, "tree", s.issue.Tree, "from", held.Phase,
		"role", held.Role, "reason", held.Reason)
	// The architect's own words where it named any, beside the cause the hold already names: the
	// controller must act on this hold, and why the architect escalated it is what it acts on.
	// They travel in a field of their own, since Reason is the word `escalated` both agents' texts
	// branch on (record.Notice.Escalation).
	return e.noticeWithController(ctx, tx, s.issue.Key, record.Notice{Kind: "held", Phase: from,
		Reason: string(record.HoldEscalated), Escalation: why, Summary: heldSummary(s)})
}

// retryHold is the owner's retry of the hold of s's task (fact): it restores the phase the hold is
// from and starts role, the role of the step the hold keeps there (heldStepRole), again
// (retryPhaseAs).
func (e *Engine) retryHold(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, fact intake.RetryOrEscalate) error {
	// The architect's own words where it named any, which the restarted role's task and the log
	// line for the release both carry; a decision that names none keeps the daemon's.
	_, err := e.retryPhaseAs(ctx, tx, s, role, cmp.Or(fact.Reason, "retry held phase"), false, "")
	return err
}

// stepMovedRefusal refuses a restart of role's step of s's task asked for one claim, asked, where
// the record names another claim on that step now (entryWorker: the claim of the run of the
// role's entry where s's task stands, else the claim the step's start will run it on), read here
// under the fact's lock: the start the restart queues on that task hands the step's entry to that
// other claim, whose step was entered for it after the caller read the step, and starting it
// again would send the retry's task to an agent the caller did not ask about. Where two tasks
// each stand at a step of one role, the claim is held to the worker of s's task's step, never to
// the role's latest row across the issue. A restart that names no claim is the architect's of the
// role's step as it stands, and is never refused here. The operator's retry names its claim's
// token whole, the role's own included (api's restartWorkedPhase, intake.RestartPhase.Claim), so
// a step that moved from the role's own claim to a numbered agent's is refused too. An issue
// whose key names no claim (recordsSteps) has no worker to refuse a restart for.
func (e *Engine) stepMovedRefusal(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, asked claim.Token) (*intake.Refusal, error) {
	if asked == "" || !recordsSteps(s.issue) {
		return nil, nil
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, role)
	if err != nil {
		return nil, err
	}
	now, err := entryWorker(s, role, entry)
	if err != nil || now == asked {
		return nil, err
	}
	return refused("PHASE_NOT_RESTARTED", fmt.Sprintf("the %s's step of %s is the claim %s's now, not %s's, so nothing restarted it",
		role, s.issue.Key, now, asked)).Refusal, nil
}

// restartPhase is the operator's retry of a phase worker through `legion claims retry` (api's
// retryClaim): the worker failed, or an operator stopped it, and a stop is no death, so no hold
// may be waiting for its architect to decide. The phase the worker works is started again, which
// is what gives it the task of that phase; an issue held for this role is restored from its hold
// first, as the architect's retry does. One whose phase another role works, or that has left the
// workflow, is refused, since starting that phase under this claim's name would run the wrong
// role. A restart that asks for a new session (`--fresh-session`) says so on the start it
// queues, so the claim forgets its recorded session in the retry that start makes and no refusal
// above can leave a session discarded for a restart that never happened. An issue held for its
// plan's unrecorded needs is refused PLAN_SINKS_HELD with the hold's words before any scope
// is read (record.SinksHold, intake.RetryOfPlanSinksHold), whatever role is named; any other issue
// its plan holds is refused as the architect's retry is (planHoldRefusal). The phase is that of
// the step the restart's claim runs (scopeOfRole: the claim's step, else the step the role runs),
// or of the held or stopped task whose step is the role's, read for that step's task, so the
// restart releases and starts that task alone; a role that runs no step of the plan and stands at
// no held or stopped one is read on the task that stands where the issue stands, whose phase the
// role works or not. scopeOfRole reads all three on one read of the plan, the last through
// standingScopeOn.
func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// An issue held for its plan's unrecorded needs is answered by that hold before any
	// scope is read: no task of such a plan merges, so the scope of a role that runs no step of it,
	// read on the task that stands where the issue stands, has no task to fall back on
	// (mergingScopeOn), and a restart of any role of it would start work the core steps nothing of.
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if sinks, held := record.SinksHold(*issue, stored); held {
		e.logOnCommit(ctx, sinksCallRefusedLine, "call", "restart", "issue", issue.Key, "generation", issue.Generation, "version", stored.Version.Version)
		return intake.Result{Refusal: intake.RetryOfPlanSinksHold(record.PlanSinksHeldCode, record.PlanSinksWords(issue.Key, stored, sinks))}, nil
	}
	s, err := e.scopeOfRole(ctx, tx, *issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	working := s.standsAt()
	works, err := e.worksAt(ctx, tx, s, working, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	if !InWorkflow(*issue) || !works {
		return refused("PHASE_NOT_RESTARTED", fmt.Sprintf("the %s does not work %s's phase %s, so nothing restarted it",
			fact.Role, issue.Key, working)), nil
	}
	if refusal, err := e.planHoldRefusal(ctx, tx, s); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(*issue, fmt.Sprintf("the operator's restart of the %s", fact.Role)), nil
	}
	if refusal, err := e.stepMovedRefusal(ctx, tx, s, fact.Role, fact.Claim); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	_, err = e.retryPhase(ctx, tx, s, operatorRetryReason, fact.FreshSession, fact.Role)
	return intake.Result{}, err
}

// retryPhase gives s's task back the phase it stands at (TaskScope.standsAt) — a held task leaves
// its hold for that phase, as TaskScope.placedAt has a put-back of a held phase read it — and
// starts that phase's worker, told why it runs again. It re-decides no CI
// result: a settlement that reached the issue while it was held moved nothing, as it would
// have moved nothing had it arrived with the issue in its phase (dispatch://INFRA-714/spec
// R1), so there is no standing red left for the retry to act on, and the restored worker reads
// the head's checks itself. From
// reviewing a review round held open may already have both of its halves - the reviewer
// completed before the hold, and its review was recorded while held - and ends here
// (reviewRound); the reviewer is started only if the round is still open, since a second
// completion of the same commit would be refused as not new. A round its reviewer completed that
// nothing would end is stuck: the reviewer's task says why, so the restarted reviewer decides
// it. The architect, who ordered the retry, is told nothing: a notice now would read as the
// reviewer's answer to its request. The pull request the round and the restarted worker's task
// read is the one of s's task (childrenHoldingSamePhaseStart, scopePullRequest): of one task of a
// plan of several, that task's own; of a plan of one task, and of a run with no plan rows, the
// issue's.
//
// freshSession is the operator's `--fresh-session`: the start it queues retries the claim in a
// new session rather than the one it recorded. An architect's retry of a held phase asks for
// none, and resumes the recorded session, whatever the claim's run of refused turns (supervise's
// freshSession).
//
// The release is logged as it commits: the issue, the phase it comes back to and the reason,
// which is the architect's own words where its retry named any. An issue that was held logs the
// release of its hold; one that stood in its phase, as an operator's stop leaves it, was held by
// nothing, so it logs a restart of that phase instead and never a release
// (dispatch://INFRA-5649 R2).
//
// A release is a phase start like any other (dispatch://INFRA-3320 R9): a release into planning
// through accepting of a parent whose Dispatch child is open moves it to awaiting_children instead,
// holding the retried phase with the task the retry would have given its worker (task) and the
// retry's reason (awaitChildren), and starts nobody. The round of a reviewing release is not read
// then: the held reviewing goes back as the first step of its walk after the implementer's
// (record.ReturnStep), testing on today's line, whatever that round came to. A retry of testing
// tells the tester of a parent to test the head merged with its base's tip, as every testing task
// of a parent does: the restart's start ends the task the retry composes with that sentence
// (restart, withBaseMergeRun).
// The release restarts the held phase on the entry it was raised on (restart raises none), so a
// phase whose role stands on an entry a role's move back raised out of retro or merging is
// restarted whatever its children are, as the admission pass leaves it (record.Run.AcceptedEntry,
// StopForChildren): the child-wait guard holds only starts from a phase before retro.
//
// Its callers have established that the tree does not linger, which is what holds every member
// where it stood.
//
// It answers the phase the issue ends in, which the caller that must write a status of its own
// reads (releaseHeldRoot): the phase it works, where nothing moved, awaiting_children where a
// child holds the start, and otherwise the phase the move took the issue to, read back from the
// record because the move's own row chose that target (transition).
//
// only is the one role whose step a retry of a join starts again, the operator's retry of that
// role's worker (restartPhase), and "" for a retry that starts each step of the join whose report
// the join has not taken; a task at no join starts the role of its one step whatever only names.
func (e *Engine) retryPhase(ctx context.Context, tx pgx.Tx, s TaskScope, reason string, freshSession bool, only claim.Role) (phase.Phase, error) {
	// The role of the step that works the task at the phase it stands at (heldStepRole), read
	// before any hold is cleared.
	role, err := heldStepRole(ctx, e.store, tx, s)
	if err != nil {
		return "", err
	}
	return e.retryPhaseAs(ctx, tx, s, role, reason, freshSession, only)
}

// retryPhaseAs is retryPhase that starts role, the role of the step that works s's task at the
// phase it stands at (TaskScope.standsAt), which its caller read before any hold was cleared
// (heldStepRole), and at a join each step of it only names, or each one, as retryPhase says.
//
// A task held at no act, whose first act never went out, has no step to start again: its release
// takes it back into the wait for that act that a task never held stands in (waitAtNoAct, as a
// task stopped there takes it, waitForFirstStep), and the design gate, the waiting line and
// admission start its first step (StartFirstPhase), so no role is started here and the issue
// stands at admitted, which has no Dispatch status of its own. That holds for a hold from admitted
// and for a hold whose origin is unknown (record.PlanTask.HoldOriginUnknown) alike: the release
// ends the hold and recovers no origin, and it reads none from the issue's copy.
func (e *Engine) retryPhaseAs(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, reason string, freshSession bool, only claim.Role) (phase.Phase, error) {
	held := s.at() == phase.Held
	from := s.standsAt()
	if held && s.walk.Stored && !s.walk.Place.Started() {
		written, err := e.waitAtNoAct(ctx, tx, &s, reason)
		if err != nil {
			return "", err
		}
		e.logOnCommit(ctx, "workflow: a task held before its first act waits for that act again", "issue", written.Key, "tree", written.Tree,
			"task", s.walk.Task, "act", "task_released", "from", from, "reason", reason)
		return written.Phase, nil
	}
	var err error
	// The retry moves no task (moveTask): from is the phase the task's place derives
	// (TaskScope.placedAt) wherever the run has plan rows, since its callers release or refuse a
	// parent held for its children, the one task whose two phases differ, before they reach here
	// (releaseHeldRoot, planHoldRefusal), so the task never moved. The held task is released at that
	// place first (releaseTask), so it runs again there and s stands at from. Its running steps are
	// read again with the hold gone (Engine.running), so a reader of the issue after the release
	// reads them as a fresh read gives, none of them held.
	if held {
		if err := e.releaseTask(ctx, tx, &s); err != nil {
			return "", err
		}
	}
	if s.issue.Running, err = e.running(ctx, tx, s); err != nil {
		return "", err
	}
	issue := s.issue
	// The daemon's own line for the release (R11), written whether or not a worker is started
	// below: the hold is gone either way, and the reason is the one the restarted role's task
	// carries. An issue no hold held writes the restart of its phase.
	if held {
		e.logOnCommit(ctx, "workflow: a held phase is released", "issue", issue.Key, "phase", from, "reason", reason)
	} else {
		e.logOnCommit(ctx, "workflow: a phase its issue stands in is restarted", "issue", issue.Key, "phase", from, "reason", reason)
	}
	open, pr, err := e.childrenHoldingSamePhaseStart(ctx, tx, s)
	if err != nil {
		return "", err
	}
	if len(open) > 0 {
		pull, err := e.startPull(ctx, tx, s, startPullFrom(s, pr))
		if err != nil {
			return "", err
		}
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return "", err
		}
		return phase.AwaitingChildren, e.awaitChildren(ctx, tx, s, from, childrenHold{Start: from,
			Task: task(issue, at, record.PhaseRow{}, reason), TaskPull: pull.snapshot(), Cause: reason, Open: open, Readmission: readmissionIn(ctx, issue.Key)})
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return "", err
	}
	issue = s.issue
	// The retry puts the issue back in the phase its worker failed in, which is a phase write
	// like any other, so it is a movement (the rule in dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return "", err
	}
	// The retry settles the review's round only where the reviewer's step runs: in reviewing, and
	// at a join whose reviewer's step runs (TaskScope.reviewOpen). At a join whose reviewer waits
	// for its agent or has reported, the round settles at the fact that ends it - the reviewer's
	// completion, a review, a pull request event or a merge-state read (settleReview, which reports
	// the reviewer's step through reportJoined) - and the join moves at settleJoin once each of its
	// steps has reported; the hand-on only starts the step. At a join the round's end is the
	// review step's report (settleReview), which moves the task only once each step of the join has
	// reported: where the task still stands at the join after it, the retry goes on and starts the
	// steps that have not reported, on the plan as that report left it.
	stuck := ""
	if s.reviewOpen() {
		reviewer, err := e.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return "", err
		}
		// The retry tells nothing of a stuck round: passed as its own before, it is stuck the same way.
		pulls, err := e.roundPullsOn(ctx, tx, s, pr)
		if err != nil {
			return "", err
		}
		r := e.reviewRound(s.roundAt(), reviewer, pulls)
		settled, err := e.settleRound(ctx, tx, s, reviewer, pulls, r, "")
		if err != nil {
			return "", err
		}
		if settled {
			if !s.walk.joins() {
				return e.phaseNow(ctx, tx, issue)
			}
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return "", err
			}
			if s.at() != from || !s.walk.joins() {
				return e.phaseNow(ctx, tx, issue)
			}
		}
		if r.outcome == roundStuck {
			stuck = ": " + r.reason
		}
	}
	// Retry each unreported step, or only the joined role the operator names.
	// Only the reviewer's task includes the reason its round is stuck.
	for _, step := range s.stepsToStart() {
		stepRole := role
		if s.walk.joins() {
			stepRole = step.walk.endingRole(step.walk.placePhase())
		}
		if only != "" && s.walk.joins() && stepRole != only {
			continue
		}
		why := reason
		if stepRole == claim.RoleReviewer {
			why += stuck
		}
		if err := e.restart(ctx, tx, step, stepRole, readPull(pr), func(at Standing) string {
			return task(step.issue, at, record.PhaseRow{}, why)
		}, freshSession); err != nil {
			return "", err
		}
	}
	// The release puts the issue back in the phase the hold is from, which is no move between
	// phases, so the merge forward stands as the hold left it; but the worker it starts again is
	// held as a worker a move starts is, where the merge of the head is owed to another role
	// (holdStartedWorker). Unlike the move into merging (askMergerAtEntry), it sends no ask: an
	// issue held from merging stands in merging while it is held (record.StandsAt), so no row of
	// the merger's ask ended for want of merging (leftMergeForwardAt), and a merge owed to the
	// worker it starts again is asked at the ready of that worker's new launch
	// (askAgainAtLaunch). Then it queues the reconcile of the tree's news as a move does after its
	// start (queueMovedNews).
	if err := e.holdStartedWorker(ctx, tx, s, pr, nil); err != nil {
		return "", err
	}
	return from, e.queueMovedNews(ctx, tx, issue)
}

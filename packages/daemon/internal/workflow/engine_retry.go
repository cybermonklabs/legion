package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// releaseHeldRoot takes a todo written on a held root whose tree does not linger: the one status
// a person's move in the Dispatch dashboard, the controller's set_status and an operator's
// `legion issue status` all reach the record as (R7). A root is held only by its plan (planHold):
// for its stopped task, or before its retro (record.HoldForChildren).
//
// The todo is a person's re-admission of the root all the same, a retry of its own however often
// the root was held and moved back to todo in its generation: every start of the root it produces
// names it, by the todo's sequence in the root's Dispatch event log (withReadmission,
// record.Readmission), so each claim those starts reach starts the hour of its failed launches over
// once for it and launches without waiting that hour out. That is each
// start this writes, and each start it leaves to a later fact, whose wait keeps the re-admission:
// the return out of awaiting_children of a root whose open children hold the restarted phase
// (record.ChildrenWait.Readmission), a step that waits for its agent (record.WaitedStart), and the
// first step of a stopped task left waiting at no act, which admission or a need's completion
// starts (waitAtNoAct, startReady).
//
// The observation is taken into the value each release writes (observedIssue), so the one row this
// transaction writes for the issue carries it with the recorded status kept, which stops
// admission — running after this handler — at its sequence fence so it never writes
// `status: todo` over the release. A root no task of which stands held writes the observation
// alone (WriteIssue).
//
// A todo on a root held for its stopped task ends the stop: a task whose work ran starts again at
// its first step (startAtFirstStep), and a task stopped before its first step went out waits for
// that step again (waitForFirstStep). Where a step of that task names a role the deployment no
// longer defines, the stop stands instead and the owner is told again (keepLostStop). A todo on a
// root held before its retro (record.HoldForChildren) leaves the hold, since the retro starts by
// itself once nothing holds the root, keeps the observation, and logs why. It queues the status the
// record keeps, the last step's, over the todo, with the reason the hold still stands posted beside
// it (heldParentWait's reason), so the person who set the todo reads why the board went back: every
// later status write of the issue is keyed on the record's status (Engine.status), the retro's
// that ends the hold among them (StartHeldRetro), and finds the board at it only once this row has
// put it back.
//
// A root whose plan holds several tasks is held where no task runs and one is held or stopped
// (issuePhaseOfTasks), so its hold is that of its held and stopped tasks together. The todo names
// no task, so each is released in task id order on its scope, by the rule above, as the one task
// of a plan of one is released. Each scope holds the observed issue; after the first release it
// is read again from the record the preceding release wrote, with the observation (scopeAgain),
// since every path above writes the issue (putScope).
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
	var holds []TaskScope
	for _, s := range scopesOn(released, stored) {
		if standsHeld(s) {
			holds = append(holds, s)
		}
	}
	if len(holds) == 0 {
		return e.WriteIssue(ctx, tx, released)
	}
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
		if s.heldFor(record.HoldForChildren) {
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
			continue
		}
		lost, isLost := w.lostFrom(1, e.cfg.Deployment)
		switch {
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
	return nil
}

// operatorRetryReason is the reason of the operator's retry of a phase (restartPhase), which the
// restarted role's task and the log line of the retry carry.
const operatorRetryReason = "the operator retried this phase's worker"

// restartReason is the daemon's own reason for a todo's end of a stopped task's stop, which the task
// of its first step's worker and the log line of the restart carry, for the same reason, and the log
// line of a task stopped before its first step that waits for that step again.
const restartReason = "the issue was set to todo while its task was stopped"

// stepMovedRefusal refuses a restart of role's step of s's task asked for one claim, asked, where
// the record names another claim on that step now (entryWorker: the claim of the run of the
// role's entry where s's task stands, else the claim the step's start will run it on), read here
// under the fact's lock: the start the restart queues on that task hands the step's entry to that
// other claim, whose step was entered for it after the caller read the step, and starting it
// again would send the retry's task to an agent the caller did not ask about. Where two tasks
// each stand at a step of one role, the claim is held to the worker of s's task's step, never to
// the role's latest row across the issue. A restart that names no claim, which no writer of
// intake.RestartPhase makes, is never refused here. The operator's and the controller's restarts
// name their claim's token whole, the role's own included (api's restartWorkedPhase,
// intake.RestartPhase.Claim), so a step that moved from the role's own claim to a numbered agent's
// is refused too. An issue whose key names no claim (recordsSteps) has no worker to refuse a
// restart for.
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
// retryClaim), and the controller's retry and fresh session of one (api's restartWorkedPhase): the
// worker failed, or an operator stopped it, and neither holds its task. The phase the worker works
// is started again, which is what gives it the task of that phase. One whose phase another role
// works, or that has left the workflow, is refused, since starting that phase under this claim's
// name would run the wrong role. A restart that asks for a new session (`--fresh-session`) says so
// on the start it queues, so the claim forgets its recorded session in the retry that start makes
// and no refusal above can leave a session discarded for a restart that never happened. An issue
// its plan holds is refused (planHoldRefusal). The phase is that of the step the restart's claim
// runs (scopeOfRole: the claim's step, else the step the role runs), or of the stopped task whose
// step is the role's, read for that step's task; a role that runs no step of the plan and stands
// at no stopped one is read on the task that stands where the issue stands, whose phase the role
// works or not. scopeOfRole reads all three on one read of the plan, the last through
// standingScopeOn.
func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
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
	return intake.Result{}, e.retryPhase(ctx, tx, s, operatorRetryReason, fact.FreshSession, fact.Role)
}

// retryPhase starts again the worker of the phase s's task stands at (TaskScope.standsAt), told why
// it runs again: the role of the step that works the task there (heldStepRole). It re-decides no CI
// result: the restarted worker reads the head's checks itself. From
// reviewing a review round may already have both of its halves - the reviewer completed before
// its claim failed, and its review was recorded since - and ends here (reviewRound); the reviewer
// is started only if the round is still open, since a second completion of the same commit would
// be refused as not new. A round its reviewer completed that nothing would end is stuck: the
// reviewer's task says why, so the restarted reviewer decides it. The pull request the round and
// the restarted worker's task read is the one of s's task (childrenHoldingSamePhaseStart,
// scopePullRequest): of one task of a plan of several, that task's own; of a plan of one task, and
// of a run with no plan rows, the issue's.
//
// freshSession is the operator's `--fresh-session`: the start it queues retries the claim in a
// new session rather than the one it recorded.
//
// The restart is logged as it commits: the issue, the phase it starts again and the reason.
//
// A restart is a phase start like any other (dispatch://INFRA-3320 R9): a restart in planning
// through accepting of a parent whose Dispatch child is open moves it to awaiting_children instead,
// holding the restarted phase with the task the restart would have given its worker (task) and the
// restart's reason (awaitChildren), and starts nobody. A restart of testing
// tells the tester of a parent to test the head merged with its base's tip, as every testing task
// of a parent does: the restart's start ends the task the retry composes with that sentence
// (restart, withBaseMergeRun).
// The restart starts the phase on the entry it was raised on (restart raises none), so a
// phase whose role stands on an entry a role's move back raised out of retro or merging is
// restarted whatever its children are, as the admission pass leaves it (record.Run.AcceptedEntry,
// StopForChildren): the child-wait guard holds only starts from a phase before retro.
//
// Its caller has established that the tree does not linger, which is what holds every member
// where it stood.
//
// only is the one role whose step a retry of a join starts again, the operator's retry of that
// role's worker (restartPhase), and "" for a retry that starts each step of the join whose report
// the join has not taken; a task at no join starts the role of its one step whatever only names.
func (e *Engine) retryPhase(ctx context.Context, tx pgx.Tx, s TaskScope, reason string, freshSession bool, only claim.Role) error {
	role, err := heldStepRole(ctx, e.store, tx, s)
	if err != nil {
		return err
	}
	from := s.standsAt()
	if s.issue.Running, err = e.running(ctx, tx, s); err != nil {
		return err
	}
	issue := s.issue
	e.logOnCommit(ctx, "workflow: a phase its issue stands in is restarted", "issue", issue.Key, "phase", from, "reason", reason)
	open, pr, err := e.childrenHoldingSamePhaseStart(ctx, tx, s)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		pull, err := e.startPull(ctx, tx, s, startPullFrom(s, pr))
		if err != nil {
			return err
		}
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return err
		}
		return e.awaitChildren(ctx, tx, s, from, childrenHold{Start: from,
			Task: task(issue, at, record.PhaseRow{}, reason), TaskPull: pull.snapshot(), Cause: reason, Open: open, Readmission: readmissionIn(ctx, issue.Key)})
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	issue = s.issue
	// The restart writes the issue in the phase its worker failed in, which is a phase write
	// like any other, so it is a movement (the rule in dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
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
			return err
		}
		// The retry tells nothing of a stuck round: passed as its own before, it is stuck the same way.
		pulls, err := e.roundPullsOn(ctx, tx, s, pr)
		if err != nil {
			return err
		}
		r := e.reviewRound(s.roundAt(), reviewer, pulls)
		settled, err := e.settleRound(ctx, tx, s, reviewer, pulls, r, "")
		if err != nil {
			return err
		}
		if settled {
			if !s.walk.joins() {
				return nil
			}
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return err
			}
			if s.at() != from || !s.walk.joins() {
				return nil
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
			return err
		}
	}
	// The restart moves no phase, so the merge forward stands as it was; but the worker it starts
	// again is held as a worker a move starts is, where the merge of the head is owed to another
	// role (holdStartedWorker). Unlike the move into merging (askMergerAtEntry), it sends no ask: a
	// merge owed to the worker it starts again is asked at the ready of that worker's new launch
	// (askAgainAtLaunch). Then it queues the reconcile of the tree's news as a move does after its
	// start (queueMovedNews).
	if err := e.holdStartedWorker(ctx, tx, s, pr, nil); err != nil {
		return err
	}
	return e.queueMovedNews(ctx, tx, issue)
}

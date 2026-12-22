package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// phaseNow is the phase issue stands in now, read back after a move wrote it (retryPhase, and
// the first step StartFirstPhase reports): the move's own row decides which phase it reaches, so
// the record is asked rather than the target named here a second time. An issue the move took
// out of the record stands where the caller last wrote it.
func (e *Engine) phaseNow(ctx context.Context, tx pgx.Tx, issue record.Issue) (phase.Phase, error) {
	moved, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || moved == nil {
		return issue.Phase, err
	}
	return moved.Phase, nil
}

// oweSlot records the approval with a request for admission to account for its slot in this
// fact. It updates the issue too, so a start written before admission sees the binding.
func (e *Engine) oweSlot(ctx context.Context, tx pgx.Tx, issue *record.Issue, binding record.SlotBinding) error {
	binding.Owed = true
	if err := e.store.BindSlot(ctx, tx, issue.Key, binding); err != nil {
		return err
	}
	issue.SlotBinding = &binding
	noteSlotOwed(ctx)
	return nil
}

// transitionSnapshot is the snapshot a transition of a task standing at at (TaskScope.at) looks
// its walk's row up with, pr that task's pull-request row: the one builder transition and
// signOffAccepts share, so the judgement of whether a sign-off accepts reads the row the
// transition takes. transition adds to it whether the close waits (Snapshot.CloseWaits) for a
// merge alone, which no sign-off's row reads.
func transitionSnapshot(at phase.Phase, pr *record.PullRequest) Snapshot {
	return Snapshot{Phase: at, HasOpenOrMergedPR: record.LetsImplementationMove(pr)}
}

func (e *Engine) transition(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest, reason string) error {
	return e.transitionReporting(ctx, tx, s, trigger, target, handoff, pr, reason, nil)
}

// transitionReporting is transition for the move of a join, reports being its steps' phases rows
// in place order: its start tells the report of each of them in place of the report of handoff
// alone (moveReport), a hold of that start keeps each (holdForChildren, holdBeforeRetro), and the
// architect is told the end of each step in place of the one the move ends (endNotices); nil
// reports is transition itself. The join's move is its one caller with reports (settleJoin).
func (e *Engine) transitionReporting(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace, handoff record.PhaseRow,
	pr *record.PullRequest, reason string, reports []record.PhaseRow) error {
	// The row comes from the table of the task's walk: the line of its plan's task, or today's
	// line for a run with no plan rows (Walk). issue and w are s's issue and walk, read again from s
	// after the move writes s below, and at is the phase s's task stands at before the move
	// (TaskScope.at), which every row, guard and count of the move is read from.
	issue, w, at := s.issue, s.walk, s.at()
	// Only a read of an open run can also decide a new run's pull request. Capture it before
	// arrive moves the task and clears that run; ended runs still judge the old work below.
	pull := startPullFrom(s, pr)
	// ended is the role whose step this move ends, read once on s's task before the move: the role
	// the step at the task's place names (Walk.endingRole), so a step of the task is never read as
	// another task's step at the same phase.
	ended := w.endingRole(at)
	snapshot := transitionSnapshot(at, pr)
	// The merge's two rows are chosen by whether the close waits (closeWait): the predicate is read
	// as at an entry into verifying now, so no read made before the merge counts, and a merge alone
	// closes nothing (D4, "A merge is not sufficient by itself").
	if trigger == TriggerPullRequestMerged {
		view, err := e.closeWaitFrom(ctx, tx, issue, e.now())
		if err != nil {
			return err
		}
		snapshot.CloseWaits = !view.wait.Done()
	}
	row, ok := w.row(at, trigger, target, snapshot)
	// A failed step of a task with plan rows that names no step to return to returns its work to
	// the step its plan reads (returnOf). A step with no step before it has no row of its fail at
	// all, and is read the same way (returnsUnnamed): where no step before it can take the work,
	// it goes on or runs again itself (R7, below).
	if !ok && !w.returnsUnnamed(at, trigger, target) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	// An attesting task has no implementation step of its own. Return only the inputs its
	// report failed, before the ordinary same-task return can stop it.
	attesting := len(s.plan.AttestedInputs(w.Task, w.Place.Position)) > 0
	if handoff.StepTask == w.Task && handoff.StepPlace > 0 {
		attesting = attesting || len(s.plan.AttestedInputs(w.Task, handoff.StepPlace)) > 0
	}
	for _, report := range reports {
		if report.StepTask == w.Task && report.StepPlace > 0 && len(s.plan.AttestedInputs(w.Task, report.StepPlace)) > 0 {
			attesting = true
		}
	}
	if w.TaskAttestations && returnsWork(trigger) && !s.plan.Implements(w.Task) && attesting {
		return e.returnAttested(ctx, tx, s, trigger, handoff, reports)
	}
	row, unreturned, err := w.returnOf(issue.Key, at, trigger, target, row, snapshot)
	if err != nil {
		return err
	}
	// R24 (rerun_early.go): a step that attests its own task before the task's last step of the
	// type implementation, and failed, runs again once the task's last step passed, as the workflow
	// core's returnWork and rerunEarly decide it on a report. A fail of such a step writes the
	// verdict fail on its row (writeEarlyFail). A fail of its run again that names no step
	// (failedAgain) returns the work to the task's last implementation step: one return of the
	// task, though that step stands after it, so its run ends returning there (returnsForward). A
	// pass of its run again (passedAgain) enters the next such step owed (owed, below), or, where
	// none is owed, is the pass of the task's last step (finish): the task moves on by that step's
	// pass row, and that step's row gives the head the pass records.
	early, err := e.readEarlyRun(ctx, tx, s)
	if err != nil {
		return err
	}
	if returnsWork(trigger) && early.stands(w) {
		if err := e.writeEarlyFail(ctx, tx, s, early.rows); err != nil {
			return err
		}
	}
	failedAgain := early.again && returnsWork(trigger) && target == (record.TaskPlace{})
	passedAgain := early.again && passesStep(trigger)
	if failedAgain {
		to := record.TaskPlace{Kind: record.PlaceStep, Position: early.last}
		row = Row{From: at, Trigger: trigger, To: record.PhaseAt(w.Line, to, record.TaskRunning), FromPlace: w.Place, ToPlace: to}
		s.returnsForward = true
	}
	// No step of the type implementation comes before the failed step, so none can take its work
	// (R7). A step that attests its own task (Walk.attestsOwnTask) returns nothing, as R24 says:
	// the task goes on by the row of that step's pass, the failed step keeps no pass (only a pass
	// records a head, below), and the next step gets its report (moveReport). Every other such
	// step runs again itself, at its own place, as one return of its task: the re-run is counted
	// as a move back is (recordPass), so the deployment's hooks read it, and its start asks for the
	// work again (record.RunEntry.MovedBack).
	goesOn := false
	if unreturned && !failedAgain {
		if w.attestsOwnTask(at) {
			passed, found := w.row(at, passTrigger(w), record.TaskPlace{}, snapshot)
			if !found {
				return fmt.Errorf("go on from the failed step of task %s of %s at %+v: its line %v holds no pass from %s", w.Task, issue.Key, w.Place, w.Line, at)
			}
			row, goesOn = passed, true
		} else {
			row = Row{From: at, Trigger: trigger, To: at, FromPlace: w.Place, ToPlace: w.Place}
		}
	}
	owed, finish := 0, false
	var lastStep Walk
	headPlace, headRow, headTrigger := w.Place, handoff, trigger
	if passedAgain {
		evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		task, _ := s.plan.TaskOf(w.Task)
		if owed = rerunOwed(w, early.last, early.rows, evidence, task.PassedHead); owed == 0 {
			var passed Row
			var found bool
			if lastStep, passed, found = w.lastStepPass(pr); !found {
				return fmt.Errorf("move task %s of %s on from its last step after the run again at %+v passed: its line %v holds no pass of that step", w.Task, issue.Key, w.Place, w.Line)
			}
			row, finish = passed, true
			headPlace, headTrigger = lastStep.Place, passTrigger(lastStep)
			headRow = phaseRowIn(early.rows, issue, lastStep, claim.Role(lastStep.Steps[len(lastStep.Steps)-1].Role))
		}
	}
	// A step's pass is the task's implementation pass only at its last step of the type
	// implementation (record.StepOfPlace of the retro, the step a failed attestation returns to).
	// A step of that type before it, such as a deployment's coder before the implementer, passes
	// with no commit and no pull request yet (api/handoff.go asks a commit of the implementer and
	// the merger alone), so it records no head. Only a step's pass records one: a merge or a close
	// into done, whose place is no step, rewrites neither head.
	//
	// The owner's sign-off of a task that implements nothing falls back, last, on the head its join
	// recorded (record.PlanTask.JoinedHead, taskJoined): a planner's report names no commit, and a
	// task has no pull request where its branch holds nothing its base lacks (the outbox's
	// openTaskPullRequest), so without the fallback the head would be empty, which SetPassedHead
	// refuses. Such a task must need a task (plan's noImplementer), so it always joins, and its join
	// records a head on a plan that attests. The fallback is last so that after a merge forward the
	// head the reviewer approved, the pull request's new one, is passed rather than the joined one
	// (LEGION, 2026-12-20 04:37:26Z).
	if w.TaskAttestations && headPlace.Kind == record.PlaceStep && w.Wait != record.StepWaitAttestation && !returnsWork(trigger) && trigger != TriggerBackward {
		last, implements := record.StepOfPlace(w.Steps, record.TaskPlace{Kind: record.PlaceRetro})
		implemented := implements && last.Position == headPlace.Position
		lastPassed := row.To == phase.Done || w.Merges && row.To == w.afterSteps()
		if implemented || lastPassed {
			task, _ := s.plan.TaskOf(w.Task)
			implementsNothing := !s.plan.Implements(w.Task)
			head := headRow.HandoffCommit
			// Final acceptance carries the reviewer's report, but accepts its approved work.
			if headRow.Decision != nil && (headTrigger == TriggerReviewApproved ||
				headTrigger == TriggerSignOff && lastPassed && headRow.Role == claim.RoleReviewer && headRow.Decision.State == "approved") {
				head = headRow.Decision.Head
			}
			if head == "" && pr != nil {
				head = pr.HeadSHA
			}
			if head == "" && trigger == TriggerSignOff && implementsNothing {
				head = task.JoinedHead
			}
			if implemented || implementsNothing {
				if err := e.store.SetPassedHead(ctx, tx, issue.Key, issue.Generation, w.Task, head); err != nil {
					return err
				}
			}
			if err := e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, w.Task, head, task.JoinedInputs); err != nil {
				return err
			}
			if s.plan, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
				return err
			}
		}
	}
	// The pass of the task's last step, its head recorded, enters the first step owed a run again
	// at that head (R24). Either entry is not moved back and counts no return, and its start is
	// told the pass's report with the words of a run again (coreworkflow.RerunWords).
	if passesStep(trigger) && early.early && !early.again && w.Place == (record.TaskPlace{Kind: record.PlaceStep, Position: len(w.Steps)}) {
		evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		task, _ := s.plan.TaskOf(w.Task)
		owed = rerunOwed(w, early.last, early.rows, evidence, task.PassedHead)
	}
	if owed > 0 {
		to := record.TaskPlace{Kind: record.PlaceStep, Position: owed}
		row = Row{From: at, Trigger: trigger, To: record.PhaseAt(w.Line, to, record.TaskRunning), FromPlace: w.Place, ToPlace: to}
		task, _ := s.plan.TaskOf(w.Task)
		reason = coreworkflow.RerunWords(task.PassedHead)
	}
	// A move back out of merging into the task's steps ends the open retro beside the merge of its
	// run stopped, as a return (endRetroBesideMerge), since the merger sent the work back.
	movedBack := owed == 0 && w.MovesBack(row)
	returned := movedBack || unreturned && !goesOn || failedAgain
	if at == phase.Merging && movedBack {
		if err := e.endRetroBesideMerge(ctx, tx, issue, record.RetroEndReturn); err != nil {
			return err
		}
	}
	if w.TaskAttestations && w.Merges && row.To == w.afterSteps() && !movedBack {
		ready, err := e.mergeAttested(ctx, tx, &s)
		if err != nil {
			return err
		}
		if !ready {
			// A run again that passed with none owed puts the task back at its last step, where it
			// waits for its attestation (the workflow core's rerunEarly): its own run ends passed.
			if finish {
				if err := e.nameMoveEnd(ctx, s, trigger, stepSite{}, handoff); err != nil {
					return err
				}
				if err := e.moveTask(ctx, tx, &s, lastStep.placePhase(), lastStep.Place, record.TaskRunning); err != nil {
					return err
				}
			}
			return e.waitAttestation(ctx, tx, s, trigger, handoff)
		}
	}
	if trigger == TriggerReviewApproved && pr != nil && handoff.Decision != nil && e.cfg.SlotRule.OrMain().BindsPastReview {
		// The entry the approval was of is the one the reviewer's run stands on where the task
		// stands (entryRunOn): the reviewer's entry is its run's.
		reviewed, err := e.entryRunOn(ctx, tx, issue, w, claim.RoleReviewer)
		if err != nil {
			return err
		}
		binding := record.SlotBinding{Tree: issue.Tree, Generation: issue.Generation, Task: w.Task,
			PullRequest: pr.Number, ReviewEntry: reviewed.Entry.Entry, Head: handoff.Decision.Head, ApprovedAt: e.now()}
		if err := e.oweSlot(ctx, tx, &s.issue, binding); err != nil {
			return err
		}
		issue = s.issue
	}
	// Every move back to an earlier phase counts the task a pass: the tester's fail, a review's
	// request for changes and a worker's backward move. The pass tells each pass through a phase
	// from the last (api/handoff.go): a move that counted none would give a completion reporting
	// the last pass's carrying commit that pass's key, answered as already received instead of
	// refused as a handoff not written anew. The move's two phases go with the pass, because the
	// move is counted under its own pair and a hook of the deployment stands on that pair
	// (recordPass, fireWorkBackHooks), so a hook sees every way the work goes back. An open,
	// unwithdrawn merge request at the current head excuses the pair's move, but not the task's
	// pass. The counters live on the walk's plan task, or on the implementer's phase row without a
	// plan (record.Store.ReturnCounts).
	//
	// The same reading goes onto the entry the start below raises, in this transaction, because
	// it is the one thing the entry fence cannot read from anywhere else: a phase re-entered by a
	// move back asks for its work to be done again, and the completion of the entry before it
	// does not answer for that however its commit reads (record.RunEntry.MovedBack, which the
	// workflow core reads when it takes a completion). It is read above (movedBack, and returned,
	// which adds a step that runs again itself), where a move back out of merging also ends the
	// retro beside the merge, and not below, because the task is moved onto row.To a few lines down,
	// which would leave the start comparing a phase with itself; the start is handed it with the
	// phase the move left (enter). A move back is one by the order of the walk's task
	// (Walk.MovesBack), its places for an issue with plan rows, so a task in another order than
	// today's counts its own moves back, a move from one step that runs as step back to another
	// counts as one, and an issue with no plan rows counts by today's line.
	//
	// A parent with an open Dispatch child starts no phase of planning through accepting
	// (dispatch://INFRA-3320 R9): the guard reads its open children after the row is chosen
	// (childrenHolding), and where one holds the start the parent moves to awaiting_children in
	// its place (holdForChildren), whatever its tree's design gate reads. It is read before the
	// counts because the counts run as they run today and say that the parent waits (R10): a move
	// back still counts its pass and its pair, but no hook of the deployment fires while no role
	// of the parent has a phase (recordPass).
	open, err := e.childrenHolding(ctx, tx, issue, s.plan, at, row.To, pr)
	if err != nil {
		return err
	}
	// A move back out of the retro or the merge is a return for a cause that stays, and it carries
	// each open defect reported in this generation for the moving task (carryReturn), which the start
	// task of the phase it reaches names, with each defect an earlier return carried for that task:
	// the returned work takes them, and this generation's merge ends them (D7). A step that runs
	// again itself is a return too (R7); a step that goes on returns nothing.
	var carried []record.Defect
	if returned {
		if err := e.recordPass(ctx, tx, s, at, row.To, pr, len(open) > 0); err != nil {
			return err
		}
		if record.AcceptedPhase(s.standsAt()) {
			if carried, err = e.carryReturn(ctx, tx, issue, w.Task); err != nil {
				return err
			}
		}
	}
	changing, err := e.carriedByChange(ctx, tx, trigger, issue)
	if err != nil {
		return err
	}
	// A parent the guard holds moves into awaiting_children in place of the start of row.To, on
	// the walk the row came from: the move names the end of the step the issue stood in as the move
	// would have, a tester's pass as passed and a fail as failed, since the parent's wait in
	// awaiting_children is what follows the step, not how it ended (holdForChildren).
	if len(open) > 0 {
		return e.holdForChildren(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, open, ended, reports,
			withChangeReasons(withCarried("", carried), changing))
	}
	// A parent whose last step is not the owner's acceptance moves into its retro by that step's
	// pass or by a move back out of merging, or into merging by that pass on the line of the retro
	// beside the merge (Walk.afterSteps), and while any of the three holds on its acceptance holds
	// it — an issue beneath it whose work has still to happen (record.WorkBeneath), a root that
	// rests on its approval still in the workflow, an open Dispatch child of it — Legion holds it
	// before its retro, and its merge on that line, instead (retroHeld, holdBeforeRetro).
	held, err := e.retroHeld(ctx, tx, issue, w, row.To)
	if err != nil {
		return err
	}
	if held.code != "" {
		return e.holdBeforeRetro(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, held, ended, reports)
	}
	// A merge whose close waits stands the issue in verifying, where no role works and nothing
	// starts (enterVerifying). Only the task that merges walks the merge (plan.Line), so s is that
	// task, done at its merge, the row's own place (Row.ToPlace).
	if row.To == phase.Verifying {
		return e.enterVerifying(ctx, tx, s, trigger, row.ToPlace, handoff, pr)
	}
	from, written, err := e.arrive(ctx, tx, &s, trigger, row.To, row.ToPlace, nil, handoff, pr, reason)
	if err != nil {
		return err
	}
	issue, w, s.returnsForward = s.issue, s.walk, false
	// The move out of admitted is where the run's work starts, and so where the plan it carries
	// out is written (WritePlan): the run's plan node, the plan whose first step is the start below.
	// The node, the move's write and the start each read w, the walk this transition read once, of
	// a run with no plan rows (gateOpened), whose node holds that walk's one task.
	if trigger == TriggerGateOpened {
		if err := e.writePlanOnWalks(ctx, tx, issue, []Walk{w}, s.plan); err != nil {
			return err
		}
	}
	// No transition stops a worker: the role whose phase this ends keeps its process, claim and
	// session until its issue closes (leave), and its phase entry ends here, not its process. The
	// workspace passes to the next role at the completion this move records, which the worker reports
	// once its handoff is committed and pushed, so the next role's start may run while that worker's
	// turn is still finishing (the issue's lifecycle lane runs its supervise rows one at a time,
	// oldest due first, and a start waits for no turn to end). From then on
	// the finished role answers questions read-only: a completion it reports is refused, since it no
	// longer works the issue's phase (handoff), and a task queued for a phase the issue has left is
	// dropped rather than sent (supervise's check of the start's run, record.Store.StepStands). A
	// move between two phases of one role - retro back to implementing on the implementer's own
	// backward move - hands the running worker the new phase's task once its turn is over, as any
	// start of a working claim does. A move no completion records - the review App's decision on a
	// round the reviewer had not completed - starts the next role the same way: that role keeps its
	// turn, its jobs, its process and its session, and the start waits for none of them.
	//
	// The rest of the move is the part a move into a phase shares with the release of a parent held
	// before its retro (startMove): the end of the waits on an issue the move accepts, the clear of
	// the starting role's handoff, the start of the phase's step, the retro beside the merge, the
	// news, the move's notice, which the release has none of, the merge forward and the take of a
	// merge already made.
	//
	// starting is the role the move starts and whose handoff startMove clears, read after arrive, on
	// the walk moveTask moved: the role the step at the task's new place names (Walk.endingRole, the
	// role whose step a later move of the task out of that phase ends), so a step of the task is
	// never read as another task's step at the same phase, as startAgent reads the role whose token
	// it names. A move of the table can enter a step of a role the deployment defines (phase.Step),
	// whose phase names no role of its own, so only the moved task's
	// step names its role; the release of a held parent enters only the retro or the merge, and
	// reads its role on its walk too (StartHeldRetro). Where the step's agent does a step of another
	// task, the core holds the step on its wait for it (CoreEvents.Start) and keeps this start whole: the
	// report of the step that ended (only the commit of a deployment step whose verdict and summary
	// the standing names, which the start after the wait reads again: deploymentReportInStanding) and
	// the pull request, the move's reason, and its mark of a move back with the phase it left, which
	// the start after the wait tells and raises in its turn. The gate's opening of a next change
	// starts its first phase, whose task names each reason the change carries, whatever its kind
	// (carriedByChange, D7), and a move back out of the retro or the merge names the defects it
	// carries (withCarried).
	starting := w.endingRole(row.To)
	// The notice that hands the architect its acceptance names each open pull request of the
	// issue's set (acceptancePart); the release of a held parent enters no acceptance.
	notice := noticeFor(trigger, issue, from, row.To, handoff, reason, ended)
	if row.To == phase.Accepting && notice.Kind != "" {
		pulls, err := e.acceptancePart(ctx, tx, issue, pr)
		if err != nil {
			return err
		}
		if notice.Reason != "" && pulls != "" {
			notice.Reason = strings.TrimSuffix(notice.Reason, ".") + "."
		}
		notice.Reason = strings.TrimSpace(notice.Reason + pulls)
	}
	if err := e.startMove(ctx, tx, s, pr, moveStart{into: row.To, role: starting, pull: pull,
		start: record.WaitedStart{StartReport: moveReport(issue, handoff, reports, priorReportsOf(w)),
			StartReason: withChangeReasons(withCarried(reason, carried), changing), StepWaitFrom: from, StartMovedBack: returned},
		notices: endNotices(notice, w, from, reports)}); err != nil {
		return err
	}
	// The issue leaves the workflow where its tasks put it in done (putScope): the move of the
	// one task of an issue to done, and of the last task of a plan of several, whose others are
	// each done. A task that does not merge is done at its last step while another task waits or
	// runs, and the issue goes on: each task whose needs that move made done starts, on the plan the
	// move's write read (startReady). The merge's move to done, where the close waits for nothing,
	// is the first: the task that merges is the last task of its plan to be done. A merge already
	// made enters merging, never done, so the move that takes it (startMove, closeMerged) is the end
	// of its move.
	if written.Phase == phase.Done {
		return e.leave(ctx, tx, written, "done", "Legion (at its merge)")
	}
	if w.State.StepsPassed() {
		return e.startReady(ctx, tx, written, s.plan, trigger, fmt.Sprintf("task %s passed its last step", w.Task))
	}
	return nil
}

// arrive writes the move of s's task into to, at place on s's walk, on trigger, in the caller's
// transaction, and answers the phase the task moved from (TaskScope.at before the move) and the
// issue as written: the end of the step the task stood in (nameMoveEnd, on the task as it stood:
// before the move, and before the start that follows ends that run and begins its own), the task's
// move (moveTask, to the place the caller names), the Dispatch status (Engine.status, with reason,
// the move's own, where moveReason posts one), and the issue's write and its mark of movement. A
// hold, where one is given, is the hold of the task at its new place for the hold's reason
// (holdTask), from the phase that place derives, which the issue's derivation reads, for every run
// with plan rows. Its running steps are then read again where the held task stands
// (readRunning), whatever the hold, since moveTask read them with no hold: the task's hold marks
// its step held (record.RunningStep.Held), and a parent's hold for its children from merging reads
// its step at its retro (record.RunningOf), so the caller reads on s the steps a fresh read of the
// issue gives. Wherever the issue's write puts the issue in held, the hold it stands in is dated
// (holdBegan): the hold given, or another task's hold where the move leaves no task running, as a
// task's move to done does while another task stands stopped. holdBegan reads the phase the
// issue's record stood in before the write, read from the record, since s's task stood where it
// stood and not where the issue did, so an issue that stood held already keeps the moment its hold
// began. s is left standing where its task now stands. The status written is the one of the phase
// the issue's write puts it in, read once on the issue and the tasks as the move leaves them
// (tasksStanding), carrying the move's reason, in one row, whatever the plan's count of tasks; the
// write (putScopeAt) then writes none of its own. So a move of one task of a parent that waits on
// its children over another task's held start writes no status: the issue stays in
// awaiting_children. For a plan of one task that phase is to, or held where a hold is given. A
// move to verifying puts the issue there over its done tasks (derivedStanding), with verifying's
// status.
func (e *Engine) arrive(ctx context.Context, tx pgx.Tx, s *TaskScope, trigger TriggerKind, to phase.Phase, place record.TaskPlace,
	hold *record.Hold, handoff record.PhaseRow, pr *record.PullRequest, reason string) (phase.Phase, record.Issue, error) {
	issue, w := &s.issue, &s.walk
	// The task of a merged issue is done at its merge, whether the issue closes there or waits in
	// verifying for its close.
	state := record.TaskRunning
	if to == phase.Done || to == phase.Verifying {
		state = record.TaskDone
	}
	if w.TaskAttestations && !w.Merges && to == phase.Done {
		state = record.TaskPassed
	}
	from := s.at()
	said := moveReason(trigger, from, to, w.endingRole(from), reason)
	if err := e.nameMoveEnd(ctx, *s, trigger, placeNamed(place, to), handoff); err != nil {
		return "", record.Issue{}, err
	}
	if err := e.moveTask(ctx, tx, s, to, place, state); err != nil {
		return "", record.Issue{}, err
	}
	if hold != nil {
		if err := e.holdTask(ctx, tx, s, hold.Reason); err != nil {
			return "", record.Issue{}, err
		}
		// moveTask read the running steps with no hold, and the task's hold marks its step held
		// (record.RunningStep.Held), so they are read again where the held task stands: at the
		// phase the hold is from, or at the retro for a parent held for its children from merging
		// (record.RunningOf).
		if err := e.readRunning(ctx, tx, s); err != nil {
			return "", record.Issue{}, err
		}
	}
	// This is the one write that moves an issue into a phase of its own, so it is where the issue's
	// run earns record.Issue.TakenBack: it has stood in a phase. The mark is a fact about that run,
	// not about the issue's history. It lasts as long as the run's record does — through the phase's
	// end and its root's leave into a linger, and into the generation re-admission opens when Legion
	// takes that same tree back, which is the work the mark was earned by and so starts again whatever
	// its links say. Every other path that opens a run starts it clean: a child's re-entry into its
	// tree (enterChild) and a child handed over as a root of its own without its run
	// (admit.Admission.readmit). The invariant: no issue is exempt from the blocker check unless the
	// run it is exempt for is the run it arrived with. The phase that carries a run is the one the
	// moved task stands in now (TaskScope.at), held where the move holds it.
	carries := carriesRun(s.at())
	if carries {
		issue.TakenBack = true
	}
	at, held, stored, err := e.tasksStanding(ctx, tx, *s)
	if err != nil {
		return "", record.Issue{}, err
	}
	status := PhaseStatus(at)
	if err := e.status(ctx, tx, *issue, status, said); err != nil {
		return "", record.Issue{}, err
	}
	if status != "" {
		issue.Status = status
	}
	// left is the phase the issue's record stood in before this write, which holdBegan reads where
	// the tasks put the issue in held: s's task stood where that task stood, not where the issue
	// did, and an issue already held for another task stays held, its hold keeping the moment it
	// began. So it is read from the record, as claimFailed reads it, and only where it is read.
	var left phase.Phase
	if at == phase.Held {
		stood, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return "", record.Issue{}, err
		}
		if stood == nil {
			return "", record.Issue{}, fmt.Errorf("move task %s of %s: the record holds no such issue", w.Task, issue.Key)
		}
		left = stood.Phase
	}
	written, err := e.putScopeAt(ctx, tx, s, at, held, stored)
	if err != nil {
		return "", record.Issue{}, err
	}
	// The issue has moved: this is the write that takes it into another phase, the plainest
	// movement there is (the rule, and what is left unmarked, in dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return "", record.Issue{}, err
	}
	// Two of the three moves into held, each of which dates its hold (holdBegan), are this write
	// where it puts the issue in held: a parent's hold before its retro (holdBeforeRetro), and
	// another task's hold where the move leaves no task running, as a task's move to done does
	// while another task stands held for a failed claim. The hold begins now, unless the issue
	// stood held already (left): its hold keeps the moment it began. A hold the write leaves on one
	// task alone, while another task's running phase decides where the issue stands
	// (tasksStanding), holds no issue and dates none.
	if heldAsWritten(written) {
		if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
			return "", record.Issue{}, err
		}
	}
	// The move out of admitted is where the run starts, for the issue and each issue above it
	// (markRunStarted). The start writes the run's row of run_retros, and with it the line the run
	// walks (record.RunRetro.RetroBesideMerge), while s's walk and its plan were read before that row
	// stood, when a run with no row reads as a run whose row holds retro_beside_merge false
	// (walkOfTask, walkLine): so both take the line the row now records, which the start that
	// follows the move tells its worker (stepsLine), and a task startReady starts after this one on
	// the same plan walks too.
	if from == phase.Admitted && carries {
		if err := e.markRunStarted(ctx, tx, *issue); err != nil {
			return "", record.Issue{}, err
		}
		if w.Stored {
			run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return "", record.Issue{}, err
			}
			if run != nil && run.RetroBesideMerge != w.RetroBesideMerge {
				w.walkLine(run.RetroBesideMerge)
				s.plan.RetroBesideMerge = run.RetroBesideMerge
			}
			if run != nil {
				w.TaskAttestations = run.TaskAttestations
				s.plan.TaskAttestations = run.TaskAttestations
			}
		}
	}
	// The journal names the task, and the phase the issue stands in beside the task's, for every
	// run with plan rows, whatever the plan's count of tasks, as the held notice names it
	// (heldSummary): a run with no plan rows has no task to name.
	if !w.Stored {
		e.logOnCommit(ctx, "workflow: phase changed", "issue", issue.Key, "tree", issue.Tree, "from", from, "to", to, "trigger", trigger, "status", written.Status)
	} else {
		e.logOnCommit(ctx, "workflow: phase changed", "issue", issue.Key, "tree", issue.Tree, "task", w.Task, "from", from, "to", to, "trigger", trigger,
			"status", written.Status, "issuePhase", written.Phase)
	}
	return from, written, nil
}

// noticeFor is what a transition of issue on trigger out of from into to tells the architect: that
// from finished, with its worker's handoff. Three moves tell it nothing (a notice of no kind, which
// notice drops). The first is its own sign-off, whose only recipient would be the architect that
// just acted. The second is the merge that closes the issue, whose close tells the architect above
// a child child-closed itself (leave) and closes the child's own architect with its other claims,
// and ends the session of a root's architect with the rest of its tree. The third is a child's gate opening,
// the move out of admitted that starts the child's first phase (StartFirstPhase). That start tells
// the architect above the child with a child-status (ChildStartedNotice), and the child's own
// architect, which the move starts (gateOpened), learns of the child from its catch-up.
//
// The gate's opening is the one move out of admitted (Table). On a tree's own root it tells the
// root's own architect, and its notice names no role: a phase-finished names the worker whose phase
// ended, and admitted has none, since its role is the architect, the role that reads this notice.
//
// A worker's own backward move (TriggerBackward, request_backward_move) keeps the phase-finished
// kind the architect's prompt routes on, and says in its reason what happened and who asked: the
// phase it moved the issue to, the role that moved it and the words that role gave. The handoff
// row a move writes is empty, so without that reason the architect reads a completion with no
// summary and no verdict and cannot tell it from a worker that finished its phase.
//
// ended is the role whose step the move ends, read on the moved task's walk before the move
// (Walk.endingRole).
func noticeFor(trigger TriggerKind, issue record.Issue, from, to phase.Phase, handoff record.PhaseRow, reason string, ended claim.Role) record.Notice {
	switch trigger {
	case TriggerGateOpened:
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			return record.Notice{}
		}
		return record.Notice{Kind: "phase-finished", Phase: from, Summary: handoff.Summary, Verdict: handoff.Verdict}
	case TriggerBackward:
		return record.Notice{Kind: "phase-finished", Role: ended, Phase: from,
			Reason: fmt.Sprintf("moved back to %s by the %s: %s", to, ended, reason)}
	case TriggerSignOff, TriggerPullRequestMerged:
		return record.Notice{}
	}
	return record.Notice{Kind: "phase-finished", Role: ended, Phase: from, Summary: handoff.Summary, Verdict: handoff.Verdict}
}

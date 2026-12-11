package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// transitionSnapshot is the snapshot a transition of issue, a task's copy, looks its walk's row up
// with, pr that task's pull-request row: the one builder transition and signOffAccepts share, so
// the judgement of whether a sign-off accepts reads the row the transition takes. transition adds
// to it whether the close waits (Snapshot.CloseWaits) for a merge alone, which no sign-off's row
// reads.
func transitionSnapshot(issue record.Issue, pr *record.PullRequest) Snapshot {
	return Snapshot{Phase: issue.Phase, HasOpenOrMergedPR: record.LetsImplementationMove(pr)}
}

func (e *Engine) transition(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest, reason string) error {
	// The row comes from the table of the task's walk: the line of its plan's task, or today's
	// line for a run with no plan rows (Walk). issue and w are s's copy and walk, read again from s
	// after the move writes s below.
	issue, w := s.issue, s.walk
	// ended is the role whose step this move ends, read once on s's copy before the move: the role
	// the step at the task's place names (Walk.endingRole), so a step of the task is never read as
	// another task's step at the same phase.
	ended := w.endingRole(issue.Phase)
	snapshot := transitionSnapshot(issue, pr)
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
	row, ok := w.row(issue.Phase, trigger, target, snapshot)
	// A failed step of a task with plan rows that names no step to return to returns its work to
	// the step its plan reads, or its task stops where no step before it can take the work
	// (returnOf). A step with no step before it has no row of its fail at all, and stops the same
	// way (returnsUnnamed).
	if !ok && !w.returnsUnnamed(issue, trigger, target) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	row, stops, err := w.returnOf(issue, trigger, target, row, snapshot)
	if err != nil {
		return err
	}
	if stops {
		return e.stopUnreturned(ctx, tx, s, endOfTransition(w, trigger, record.PlacedAt(issue), stepSite{}, handoff))
	}
	// A move back out of merging into the task's steps, including one that stops the task at a step
	// of a role the deployment no longer defines (stopLostRole), ends the open retro beside the merge
	// of its run stopped, as a return (endRetroAtReturn), since the merger sent the work back.
	movedBack := w.MovesBack(row)
	if issue.Phase == phase.Merging && movedBack {
		if err := e.endRetroAtReturn(ctx, tx, issue); err != nil {
			return err
		}
	}
	// A move into the step of a role the deployment no longer defines starts no role: the task
	// stops where it stands, naming the step (stopLostRole), and the step it stood at ends as the
	// move would have ended it. A move to done moves into no step: the last step of a line with no
	// merge stays the task's place (Row.ToPlace), and nothing starts there.
	if lost, ok := w.lostAt(row.ToPlace, e.cfg.Deployment); ok && row.To != phase.Done {
		return e.stopLostRole(ctx, tx, s, lost, endOfTransition(w, trigger, record.PlacedAt(issue), stepSite{}, handoff))
	}
	if trigger == TriggerReviewApproved && pr != nil && handoff.Decision != nil && e.cfg.SlotRule.OrMain().BindsPastReview {
		binding := record.SlotBinding{Tree: issue.Tree, Generation: issue.Generation, Task: w.Task,
			PullRequest: pr.Number, ReviewEntry: handoff.Entry, Head: handoff.Decision.Head, ApprovedAt: e.now()}
		if err := e.oweSlot(ctx, tx, &s.issue, binding); err != nil {
			return err
		}
		issue = s.issue
	}
	// Two counters move here, and they count different things. Every move back to an earlier phase
	// counts the task a pass: the tester's fail, a review's request for changes and a worker's
	// backward move. The pass tells each pass through a phase from the last
	// (api/handoff.go): a move that counted none would give a completion reporting the last pass's
	// carrying commit that pass's key, answered as already received instead of refused as a handoff
	// not written anew. The move's two phases go with the pass, because the move is counted under
	// its own pair and a hook of the deployment stands on that pair (recordPass,
	// fireWorkBackHooks), so a hook sees every way the work goes back and not the review's alone.
	// The round is the review's alone — it counts the review rounds review_round_cap bounds, so
	// only a review that requested changes moves it, and a send-back for anything else leaves it
	// where it stands. An open, unwithdrawn merge request at the current head excuses both the
	// cap's round and the pair's move (recordRound, recordPass), but not the task's pass. The
	// counters live on the walk's plan task, or on the implementer's phase row without a plan
	// (record.Store.ReturnCounts).
	//
	// The same reading goes onto the entry the start below raises, in this transaction, because
	// it is the one thing the entry fence cannot read from anywhere else: a phase re-entered by a
	// move back asks for its work to be done again, and the completion of the entry before it
	// does not answer for that however its commit reads (record.PhaseRow.EntryMovedBack,
	// intake.EntryFence, which the completion route and the workflow's handoff both judge). It is
	// read above (movedBack), where a move back out of merging also ends the retro beside the
	// merge, and not below, because issue.Phase is moved onto row.To a few lines down, which would
	// leave the start comparing a phase with itself; the start is handed it with the phase the
	// move left (enter). A move back is one by the order of the walk's task (Walk.MovesBack),
	// its places for an issue with plan rows, so a task in another order than today's counts its
	// own moves back, a move from one step that runs as step back to another counts as one, and an
	// issue with no plan rows counts by today's line.
	//
	// A parent with an open Dispatch child starts no phase of planning through accepting
	// (dispatch://INFRA-3320 R9): the guard reads its open children after the row is chosen
	// (childrenHolding), and where one holds the start the parent moves to awaiting_children in
	// its place (holdForChildren), whatever its tree's design gate reads. It is read before the
	// counts because the counts run as they run today and say that the parent waits (R10): a move
	// back still counts its pass and its pair, but no hook of the deployment fires while no role
	// of the parent has a phase (recordPass), and a request for changes still counts its round,
	// whose cap message says the parent waits on its children rather than that its worker
	// started (recordRound).
	open, err := e.childrenHolding(ctx, tx, issue, row.To, pr)
	if err != nil {
		return err
	}
	// A move back out of the retro or the merge is a return for a cause that stays, and it carries
	// each open defect reported in this generation (carryReturn), which the start task of the phase
	// it reaches names: the returned work takes them, and this generation's merge ends them (D7).
	var carried []record.Defect
	if movedBack {
		if err := e.recordPass(ctx, tx, s, issue.Phase, row.To, pr, len(open) > 0); err != nil {
			return err
		}
		if record.AcceptedPhase(record.StandsAt(issue)) {
			if carried, err = e.carryReturn(ctx, tx, issue); err != nil {
				return err
			}
		}
	}
	if trigger == TriggerReviewRejected {
		if err := e.recordRound(ctx, tx, issue, w, pr, open); err != nil {
			return err
		}
	}
	// A parent the guard holds moves into awaiting_children in place of the start of row.To, on
	// the walk the row came from: the move names the end of the step the issue stood in as the move
	// would have, a tester's pass as passed and a fail as failed, since the parent's wait in
	// awaiting_children is what follows the step, not how it ended (holdForChildren).
	if len(open) > 0 {
		return e.holdForChildren(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, open, ended)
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
		return e.holdBeforeRetro(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, held, ended)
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
	issue, w = s.issue, s.walk
	// The move out of admitted is where the run's work starts, and so where the plan it carries
	// out is written (WritePlan): the run's plan node, the plan whose first step is the start below.
	// The node, the move's write and the start each read w, the walk this transition read once.
	if trigger == TriggerGateOpened {
		if err := e.writePlanOn(ctx, tx, issue, w); err != nil {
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
	// dropped rather than sent (supervise.Deps's PhaseHolds). A move between two phases of one role -
	// retro back to implementing on the implementer's own backward move - hands the running worker
	// the new phase's task once its turn is over, as any start of a working claim does. A move no
	// completion records - the review App's decision on a round the reviewer had not completed -
	// starts the next role the same way: that role keeps its turn, its jobs, its process and its
	// session, and the start waits for none of them.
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
	// which phase.RoleFor names no role for, so only the moved task's step names its role; the
	// release of a held parent enters only the retro or the merge, and reads its role by phase
	// (StartHeldRetro). Where the step's agent does a step of another task, the step waits for it
	// (waitForAgent) and keeps this start whole: the report of the step that ended and the pull
	// request, the move's reason, and its mark of a move back with the phase it left, which the
	// start after the wait tells and raises in its turn. The gate's opening of a next change starts
	// its first phase, whose task names each reason the change carries, whatever its kind
	// (carriedByChange, D7), and a move back out of the retro or the merge names the defects it
	// carries (withCarried).
	starting := w.endingRole(issue.Phase)
	changing, err := e.carriedByChange(ctx, tx, trigger, issue)
	if err != nil {
		return err
	}
	report, err := startReport(issue, handoff, pr)
	if err != nil {
		return err
	}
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
	if err := e.startMove(ctx, tx, s, pr, moveStart{into: row.To, role: starting,
		start: record.WaitedStart{StartReport: report,
			StartReason: withChangeReasons(withCarried(reason, carried), changing), StepWaitFrom: from, StartMovedBack: movedBack},
		notice: notice}); err != nil {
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
	if w.State == record.TaskDone {
		return e.startReady(ctx, tx, written, s.plan, trigger, fmt.Sprintf("task %s passed its last step", w.Task))
	}
	return nil
}

// arrive writes the move of s's task into to, at place on s's walk, on trigger, in the caller's
// transaction, and answers the phase the copy moved from and the issue as written: the end of the
// step the copy stood in (nameMoveEnd, on the copy as it stood: before the phase write, and before
// the start that follows ends that run and begins its own), the task's move with the copy's phase
// (moveTask, to the place the caller names), the Dispatch status (Engine.status, with reason, the
// move's own, where moveReason posts one), and the issue's write and its mark of movement. A hold,
// where one is given, overlays the phase the task's new place derives, which its From names, and
// holds the task too (holdTask), whose hold the issue's derivation reads, for every run with plan
// rows. Its running steps are then read again under that hold (readRunning), whatever the hold,
// since moveTask read them with no hold: the task's hold marks its step held
// (record.RunningStep.Held), and a parent's hold for its children from merging reads its step at
// its retro (record.RunningOf), so the caller reads on the copy it holds the steps a fresh read of
// it gives. Wherever the issue's write puts the issue in held, the hold it stands in is dated
// (holdBegan): the hold
// given, or another task's hold where the move leaves no task running, as a task's move to done
// does while another task stands stopped. holdBegan reads the phase the issue's record stood in
// before the write. Where the run has plan rows and its tasks put the issue in held, that phase is
// read from the record, since s's copy stands where the moved task stood, so an issue that stood
// held already keeps the moment its hold began; a run with no plan rows writes its copy as the
// record. s's copy is left standing where its task now stands. The status written is the one of
// the phase the issue's write puts it in, read once on the copy and the tasks as the move leaves
// them (tasksStanding), carrying the move's reason, in one row, whatever the plan's count of
// tasks; the write (putStanding) then writes none of its own. So a move of one task of a parent
// that waits on its children over another task's held start writes no status: the issue stays in
// awaiting_children. For a plan of one task and a run with no plan rows that phase is to, or held
// where a hold is given. A move to verifying puts the issue there over its done tasks
// (derivedStanding), with verifying's status.
func (e *Engine) arrive(ctx context.Context, tx pgx.Tx, s *TaskScope, trigger TriggerKind, to phase.Phase, place record.TaskPlace,
	hold *record.Hold, handoff record.PhaseRow, pr *record.PullRequest, reason string) (phase.Phase, record.Issue, error) {
	issue, w := &s.issue, &s.walk
	// The task of a merged issue is done at its merge, whether the issue closes there or waits in
	// verifying for its close.
	state := record.TaskRunning
	if to == phase.Done || to == phase.Verifying {
		state = record.TaskDone
	}
	said := moveReason(trigger, issue.Phase, to, reason)
	if err := e.nameMoveEnd(ctx, *w, *issue, trigger, placeNamed(place, to), handoff); err != nil {
		return "", record.Issue{}, err
	}
	from := issue.Phase
	if err := e.moveTask(ctx, tx, s, to, place, state); err != nil {
		return "", record.Issue{}, err
	}
	issue.Hold = nil
	if hold != nil {
		overlay := *hold
		overlay.From = issue.Phase
		issue.Phase, issue.Hold = phase.Held, &overlay
		if err := e.holdTask(ctx, tx, s, overlay.Reason); err != nil {
			return "", record.Issue{}, err
		}
		// moveTask read the running steps with no hold, and the task's hold marks its step held
		// (record.RunningStep.Held), so they are read again under the hold: at the phase the hold
		// is from, or at the retro for a parent held for its children from merging
		// (record.RunningOf).
		if err := e.readRunning(ctx, tx, issue); err != nil {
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
	// run it is exempt for is the run it arrived with.
	if issue.CarriesRun() {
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
	// left is the phase the issue's record stood in before this write, which holdBegan reads. A
	// copy read for one task of a plan stands where that task stood (scopeStanding), not where the
	// issue did: an issue already held for another task stays held, and its hold keeps the moment
	// it began. So where the tasks put the issue in held, left is read from the record, as stopTask
	// reads it. A run with no plan rows writes its copy as the record, so its copy's phase is the
	// record's.
	left := from
	if s.plan != nil && at == phase.Held {
		stood, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return "", record.Issue{}, err
		}
		if stood == nil {
			return "", record.Issue{}, fmt.Errorf("move task %s of %s: the record holds no such issue", w.Task, issue.Key)
		}
		left = stood.Phase
	}
	written, err := e.putStanding(ctx, tx, s, at, held, stored)
	if err != nil {
		return "", record.Issue{}, err
	}
	// The issue has moved: this is the write that takes it into another phase, the plainest
	// movement there is (the rule, and what is left unmarked, in dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return "", record.Issue{}, err
	}
	// Two of the four moves into held, each of which dates its hold (holdBegan), are this write
	// where it puts the issue in held: the hold the move writes, a parent's before its retro
	// (holdBeforeRetro), and another task's hold where the move leaves no task running, as a task's
	// move to done does while another task stands stopped. The hold begins now, unless the issue
	// stood held already (left): its hold keeps the moment it began. A hold the write leaves on the
	// copy alone, while another task's running phase decides where the issue stands
	// (tasksStanding), holds no issue and dates none.
	if standsHeld(written) {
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
	if from == phase.Admitted && issue.CarriesRun() {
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
		}
	}
	// The journal names the task, and the phase the issue stands in beside the task's, only where
	// the plan holds a choice of tasks (textNamesTask): a plan of one task, and a run with no plan
	// rows, name neither.
	if !textNamesTask(*s) {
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
// and suspends a root's architect with the rest of its tree. The third is a child's gate opening,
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

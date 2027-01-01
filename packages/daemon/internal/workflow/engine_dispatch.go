package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) dispatchIssue(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if !signOffWriteAhead(issue, fact) {
		if err := e.readBasisOnCue(ctx, tx, fact); err != nil {
			return intake.Result{}, err
		}
	}
	if fact, err = SettleRetainedRepository(fact, issue); err != nil {
		return intake.Result{}, err
	}
	cancelled := fact.Status == record.DoneStatus && fact.Parent != "" && fact.CancelledCloseSeq > 0 && fact.CancelledCloseSeq <= fact.Seq
	if issue == nil {
		if fact.OutdatedBy != 0 {
			return intake.Result{}, nil
		}
		// A child whose managing parent cancelled its close opens no work, so it takes no row of
		// its own. Its parent still gets the decision the cancellation makes due.
		if cancelled {
			return intake.Result{}, e.wakeParentOfCancelledChild(ctx, tx, fact.Parent, fact.Key)
		}
		return e.recordChildUnderLiveTree(ctx, tx, fact)
	}
	if e.TaskRootStatusWaitsForHistory(*issue, fact) ||
		e.NeedsTaskRootReopen(*issue, fact) && !intake.TaskRootReopened(ctx, fact.Key, fact.Seq) {
		return intake.Result{}, nil
	}
	listedTodo := listedTodoTaken(ctx, *issue, fact)
	judgedAgain := intake.HeldCloseJudged(ctx, fact.Key, fact.Seq) && HeldAgentClose(*issue, fact.Seq)
	if !issue.Outdates(record.EventSeq, fact.Seq) {
		markFirstEvent(ctx, issue.Key, fact.Seq)
		previousParent := ""
		if issue.Parent != nil {
			previousParent = *issue.Parent
		}
		if fact.Parent != previousParent {
			runs, err := factRunsOf(ctx)
			if err != nil {
				return intake.Result{}, err
			}
			runs.parentChanged = true
		}
		if err := e.ApplyRepositoryChange(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		if err := e.tellReparented(ctx, tx, issue, fact, ""); err != nil {
			return intake.Result{}, err
		}
	}
	if consumed, err := e.rejectStaleHandover(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
	}
	if issue.Outdates(record.EventSeq, fact.Seq) && !judgedAgain {
		if !listedTodo {
			return intake.Result{}, nil
		}
		runs, err := factRunsOf(ctx)
		if err != nil {
			return intake.Result{}, err
		}
		runs.listedResumeIssue, runs.listedResumeSeq = issue.Key, fact.Seq
	}
	if !fact.DaemonActor && !fact.ResolvedOnly && !judgedAgain {
		if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
			return intake.Result{}, err
		}
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) && fact.Status == record.DoneStatus &&
		fact.FoldedCloseSeq > 0 && fact.FoldedCloseSeq <= fact.Seq {
		if issue.Outdates(record.EventSeq, fact.FoldedCloseSeq) {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		if fact.LinksKnown {
			if _, err := e.takeLinks(ctx, tx, *issue, fact.Links); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.leaveCancelledChild(ctx, tx, *issue, fact)
	}
	if cancelled && !issue.Outdates(record.EventSeq, fact.CancelledCloseSeq) {
		if err := e.leaveCancelledChild(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.wakeParentOfCancelledChild(ctx, tx, fact.Parent, fact.Key)
	}
	// A root's own todo older than the record (listedTodoTaken) keeps the links the newer record took.
	if fact.LinksKnown && !(fact.Seq > 0 && fact.Seq < issue.LastDispatchSeq) {
		moved, err := e.takeLinks(ctx, tx, *issue, fact.Links)
		if err != nil || moved {
			return intake.Result{}, err
		}
		if issue, err = e.store.Issue(ctx, tx, fact.Key); err != nil || issue == nil {
			return intake.Result{}, err
		}
	}
	if issue.Phase == phase.Verifying && fact.Type == "issue.closed" && fact.Status == record.DoneStatus && !endedClose(fact) &&
		fact.VerifiedCloseAt == nil && fact.DispatchUser() == "" && (fact.ActorSession != "" || fact.DaemonActor) {
		missing, err := e.carriedHeadsMissing(ctx, tx, *issue, fact)
		if err != nil {
			return intake.Result{}, err
		}
		if missing {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
	}
	taskClose := taskSynchronize && fact.Type == "issue.closed" && fact.Status == record.DoneStatus
	taskRootClose := taskClose && claim.IsTreeRoot(issue.Key, issue.Tree)
	verifiedTaskClose := taskClose && fact.VerifiedCloseAt != nil
	verifiedTaskRootClose := verifiedTaskClose && taskRootClose
	if verifiedTaskClose || taskClose && issue.ClosedOnChecksAt != nil {
		issue.ClosedOnChecksAt = fact.VerifiedCloseAt
		if verifiedTaskRootClose {
			issue.NextChange = 0
		}
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return intake.Result{}, err
		}
	}
	removed := false
	if left, err := e.labelRemoved(ctx, tx, *issue, fact); err != nil || left && !(taskStopMarked(ctx, issue.Key) && record.OutOfWorkflow(fact.Status)) {
		return intake.Result{}, err
	} else if left {
		if issue, err = e.store.Issue(ctx, tx, fact.Key); err != nil || issue == nil {
			return intake.Result{}, err
		}
		removed = true
	}
	resumed := false
	if issue.StoppedBy != "" {
		if !taskSynchronize && authorizedStoppedTodo(*issue, fact) {
			if _, err := e.store.ResumeStopped(ctx, tx, issue.Key); err != nil {
				return intake.Result{}, err
			}
			issue.StoppedBy = ""
			resumed = true
		} else if fact.Status != "" && !record.OutOfWorkflow(fact.Status) {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
	}
	if reopen := intake.TaskChildReopenOf(ctx, fact); reopen != nil {
		retained, err := e.retainTaskChildReopen(ctx, tx, *issue, reopen)
		if err != nil {
			return intake.Result{}, err
		}
		if len(retained) != 0 {
			return intake.Result{}, e.reenterChild(ctx, tx, *issue, fact, retained)
		}
	}
	closedAgain := fact.Status == issue.Status && fact.Status == record.DoneStatus && issue.Phase == phase.Done &&
		fact.Status != issue.DispatchStatus && !fact.DaemonActor
	// A child left at done whose record already reads todo re-enters on its own authorized move back to
	// todo, as one whose hold the custody write cleared on that move.
	childMovesBack := !claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase == phase.Done && TodoMoveClearsStop(*issue, fact)
	untakenPark := ParkNotTaken(*issue, fact)
	if !resumed && fact.Status == issue.Status && !closedAgain && !childMovesBack && !untakenPark {
		if parkedVerificationRoot(*issue) && fact.Status != issue.DispatchStatus {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		return intake.Result{}, nil
	}
	// An authorized move back to todo is a move though the record already shows todo, as a todo kept
	// while the issue was held leaves it, or an own write the record missed. On the native route the
	// custody write cleared the stop on this same move (TodoMoveClearsStop): a child re-enters on it,
	// and a root is left to admission, which re-admits it on that move. Kept status would record the
	// move's sequence, and admission would read the fact as outdated.
	moveBack := TodoMoveClearsStop(*issue, fact) || parkedVerificationRoot(*issue) && personMovesToTodo(*issue, fact)
	if !resumed && fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) && !moveBack && !untakenPark && !judgedAgain {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if staleOwnEcho(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	carried := ParkCarried(*issue, fact)
	if carried && !record.VerificationParked(*issue) {
		issue.Status = fact.Status
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if kept, err := e.sessionStatusWrite(ctx, tx, *issue, fact, resumed); err != nil || kept {
		return intake.Result{}, err
	}
	if taken, err := e.verificationPark(ctx, tx, *issue, fact); err != nil || taken {
		return intake.Result{}, err
	}
	if record.OutOfWorkflow(fact.Status) {
		if fact.Status != record.DoneStatus && ClosedHere(*issue) {
			return intake.Result{}, e.keepClosed(ctx, tx, *issue, fact)
		}
		ownClose := fact.Status == record.DoneStatus && fact.DaemonActor
		drop := e.store.DropStatusWrites
		if ownClose {
			drop = e.store.DropStatusWritesBesideClose
		}
		if err := drop(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		if fact.Status == record.DoneStatus && closedAgain {
			return intake.Result{}, nil
		}
		left := *issue
		if fact.Status == record.DoneStatus {
			if person := fact.DispatchUser(); taskRootClose && !verifiedTaskRootClose && person != "" &&
				(issue.Phase == phase.Verifying || record.OnNextChange(*issue)) {
				if err := e.recordManualRootClose(ctx, tx, issue.Key, person); err != nil {
					return intake.Result{}, err
				}
				left.NextChange = 0
			}
			left.Status = fact.Status
			if err := e.WriteIssue(ctx, tx, left); err != nil {
				return intake.Result{}, err
			}
			if issue.StoppedBy == "" && record.VerificationParked(*issue) {
				if err := e.resumeChecks(ctx, tx, left); err != nil {
					return intake.Result{}, err
				}
			}
		}
		var kept []claim.Token
		if verifiedTaskRootClose && len(fact.TaskCloseRetros) > 0 {
			kept, err = taskCloseRetroClaims(ctx, tx, left, fact.TaskCloseRetros)
			if err != nil {
				return intake.Result{}, err
			}
		}
		actor := parkStopActor(fact)
		holds := actor != record.StopActorUnnamed
		// A park carried over a stop the record holds keeps that stop. An older release recorded a
		// verification park with no stop: a person's park of it is a stop of its own.
		if carried && left.StoppedBy != "" {
			fenced, err := e.spareTree(ctx, tx, left, nil)
			if err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.leaveCutting(ctx, tx, left, fact.Status, movedBy(fact), true, holds && stopsWork(fact.Status), fenced, kept...)
		}
		if parked, err := e.managingParentPark(ctx, tx, left, fact); err != nil || parked {
			return intake.Result{}, err
		}
		return intake.Result{}, e.leaveHolding(ctx, tx, left, fact.Status, movedBy(fact), removed || holds, stopSeq(fact), actor, kept...)
	}
	if fact.Status == "todo" && claim.IsTreeRoot(issue.Key, issue.Tree) && !issue.Readmittable() && record.HeldFor(*issue, record.HoldTaskStopped) {
		return intake.Result{}, e.releaseStoppedRoot(ctx, tx, *issue, fact)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return intake.Result{}, e.ReenterChild(ctx, tx, *issue, fact)
	}
	return intake.Result{}, nil
}

// HeldAgentClose reports whether issue stands in verifying on the close at seq that the check of its
// carried heads kept there: Dispatch shows it done, the record does not, and that close is the last
// event the record took. Such a close is judged again once Dispatch shows a delivery it lacked.
func HeldAgentClose(issue record.Issue, seq int64) bool {
	return seq > 0 && issue.LastDispatchSeq == seq && issue.Phase == phase.Verifying &&
		issue.DispatchStatus == record.DoneStatus && issue.Status != record.DoneStatus
}

func endedClose(fact intake.DispatchIssue) bool {
	return fact.FoldedCloseSeq > 0 && fact.FoldedCloseSeq <= fact.Seq || fact.CancelledCloseSeq > 0 && fact.CancelledCloseSeq <= fact.Seq
}

func (e *Engine) carriedHeadsMissing(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	carried, err := e.store.CarriedUnmergedHeads(ctx, tx, issue.Key, issue.Generation)
	if err != nil || len(carried) == 0 {
		return false, err
	}
	var proven, missing []string
	for _, head := range carried {
		if slices.ContainsFunc(fact.DeliveredCommits, func(commit string) bool { return strings.EqualFold(commit, head.Head) }) {
			proven = append(proven, head.Head)
		} else {
			missing = append(missing, head.Head)
		}
	}
	if err := e.store.ProveCarriedUnmergedHeads(ctx, tx, issue.Key, issue.Generation, proven, e.now()); err != nil {
		return false, err
	}
	if len(missing) == 0 {
		return false, nil
	}
	e.logOnCommit(ctx, "workflow: an agent's done of a verifying issue is kept in verifying: the Dispatch workflow read at the done shows no delivery of a head its change carries",
		"issue", issue.Key, "generation", issue.Generation, "heads", missing)
	return true, nil
}

// wakeParentOfCancelledChild gives the parent of a cancelled child the decision the cancellation
// makes due, at the cancellation rather than at the next admission pass. The close judgment stays
// Dispatch's: what the daemon owes the parent is a fresh look at the wait the cancelled child has
// just ended, which is the return from awaiting_children, and the close request that return
// enqueues where it lands at done. #13824 asked a close read of the parent here; that reader went
// with the daemon's own close wait, and this return is what the tree has in its place.
//
// The parent keeps waiting while the Dispatch mirror still shows another child of it open, so a
// cancellation of one child of several moves nothing.
func (e *Engine) wakeParentOfCancelledChild(ctx context.Context, tx pgx.Tx, parentKey, child string) error {
	parent, err := e.store.Issue(ctx, tx, parentKey)
	if err != nil || parent == nil || !parent.WaitsOnChildren() || !record.InWorkflow(*parent) {
		return err
	}
	children, err := e.store.DispatchChildren(ctx, tx, []string{parentKey})
	if err != nil {
		return err
	}
	for _, row := range children[parentKey] {
		if row.Key == child || row.Status == record.DoneStatus {
			continue
		}
		return nil
	}
	e.logOnCommit(ctx, "workflow: a cancelled child ends its parent's wait", "issue", parentKey, "child", child,
		"tree", parent.Tree, "phase", parent.Phase)
	return e.ReturnFromChildren(ctx, tx, *parent)
}

func (e *Engine) recordManualRootClose(ctx context.Context, tx pgx.Tx, issue, person string) error {
	ended, retained, err := e.store.CloseDefectsAtClose(ctx, tx, issue, person, record.DefectClosedByPerson, e.now())
	if err != nil {
		return err
	}
	var body strings.Builder
	fmt.Fprintf(&body, "A person closed %s before the checks of its goal closed it.", issue)
	retainedIDs := make([]int64, 0, len(retained))
	for _, request := range retained {
		fmt.Fprintf(&body, "\nRequest %d stays open.", request.ID)
		retainedIDs = append(retainedIDs, request.ID)
	}
	e.logOnCommit(ctx, "workflow: a person closed an issue before its checks closed it", "issue", issue,
		"person", person, "ended", ended, "requests_left_open", retainedIDs)
	return e.enqueue(ctx, tx, issue, record.MessagePost{Body: body.String()})
}

// labelRemoved stops an issue whose legion label a person or its controller removed, or one whose
// stop the task custody write of the same fact marked. Dispatch sends the issue with handed_over
// false where it stood handed over, and the issue is still in the workflow, so the removal is a stop
// of the same shape as a backlog move: it takes the leave of the labelRemovedLeave status, which
// reaches the members and the trees beneath and releases each agent's process.
//
// A tree root the admission still has in its waiting line is left to the admission, which drops an
// unlabelled root from the line by itself; a stop that already holds such a root still ends the runs
// beneath it here. A root whose tree has run is stopped here: leaving that one to the admission would
// leave its running agents going, which is what the stop exists to end.
//
// An issue a park already took out of the workflow is stopped too (parkedLabelStop), and answers
// false: it has nothing of its own left to leave.
func (e *Engine) labelRemoved(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	proven := fact.PersonActor != "" || controllerStatusWrite(fact) || fact.LabelSetter == string(claim.RoleController) ||
		taskStopMarked(ctx, issue.Key) && !record.OutOfWorkflow(issue.Status)
	if !proven {
		return false, nil
	}
	if !issue.HandedOver || fact.HandedOver {
		return false, nil
	}
	if !record.InWorkflow(issue) && !issue.Lingers() {
		return false, e.parkedLabelStop(ctx, tx, issue, fact)
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		lifecycle, gate, err := record.RootFacts(ctx, e.store, tx, issue, e.cfg.Steps)
		if err != nil {
			return false, err
		}
		if record.QueuedRoot(issue, lifecycle, gate) {
			return false, nil
		}
		if record.StoppedQueuedRoot(issue, lifecycle, gate) {
			in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: record.StopLabelRemoved, BySeq: labelStopSeq(fact), LeaveStatus: labelRemovedLeave}
			won, err := e.fenceStop(ctx, tx, issue.Key, in)
			if err == nil && won {
				_, err = e.ApplyStop(ctx, tx, issue, in)
			}
			return false, err
		}
	}
	return true, e.leaveHolding(ctx, tx, issue, labelRemovedLeave, movedBy(fact), true, labelStopSeq(fact), record.StopActorUnnamed)
}

// parkedLabelStop takes a label removal on an issue that a move to backlog, icebox or triage already
// took out of the workflow. Removing the label stops the local teams on all open descendants (R36),
// also after a park: work that joined the issue's subtree after its park and before the removal
// runs beneath it, and where that work's own notice of the removal is lost, only this stop reaches
// it. Work that joined after the removal is spared. That holds also where the same write moves the
// issue to todo: without its label the issue does not return to the workflow. A removal that closes
// the issue is left to the close. The issue has no session of its own left to end. A descendant
// another stop already holds keeps that stop, and one that task custody marked for this removal in
// the same fact is released (WithTaskStopMarks). The stop claims each issue it reaches at the
// removal's own sequence, as the removal's notice on that issue does, so of the two, the second
// releases nothing and ends no session again. It runs only where the issue worker walked Dispatch's
// subtree for this stop (stopWalked): without that walk it has no list of the work that joined after
// the removal, so it would end work the removal never reached; that work takes the stop from its own
// notice, if Dispatch sent it one.
func (e *Engine) parkedLabelStop(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if !stopWalked(ctx, issue.Key) {
		return nil
	}
	if !record.OutOfWorkflow(issue.Status) || issue.Status == record.DoneStatus || fact.Status == record.DoneStatus {
		return nil
	}
	in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: record.StopLabelRemoved, BySeq: labelStopSeq(fact),
		LeaveStatus: labelRemovedLeave}
	reaches, err := e.stopReaches(ctx, tx, issue)
	if err != nil {
		return err
	}
	in.SparesIssue = reaches[issue.Key] != stopReachesIssue
	if !in.SparesIssue {
		if won, err := e.fenceStop(ctx, tx, issue.Key, in); err != nil || !won {
			return err
		}
	}
	_, err = e.ApplyStop(ctx, tx, issue, in)
	return err
}

func RunsNextChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && record.InWorkflow(issue) && issue.Phase != phase.Held && issue.Phase != phase.Verifying
}

func (e *Engine) keepNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	e.logOnCommit(ctx, "workflow: a todo on a child whose next change runs keeps that change", "issue", issue.Key,
		"generation", issue.Generation, "phase", issue.Phase, "status", issue.Status, "sequence", fact.Seq)
	return e.keepStatus(ctx, tx, issue, fact)
}

// controllerStatusWrite is a status move the project's controller made: the daemon's own write the
// controller asked for, a move Dispatch itself attributed to the controller's session, or a status
// Dispatch marked status_role controller that intake reads as the controller's request.
func controllerStatusWrite(fact intake.DispatchIssue) bool {
	return fact.ControllerMove() || fact.ControllerStatusMove || fact.Requester == claim.RoleController
}

func parkStopActor(fact intake.DispatchIssue) string {
	switch {
	case fact.PersonActor != "" && stopSeq(fact) > 0:
		return record.StopActorOf("user", fact.PersonActor, false)
	case controllerStatusWrite(fact):
		return record.StopActorController
	case fact.ActorSession != "" && stopSeq(fact) > 0:
		return record.StopActorOf("session", fact.ActorSession, false)
	}
	return record.StopActorUnnamed
}

// TodoMoveClearsStop is an authorized move of issue back to todo: the issue's own status change to
// todo, or the daemon's own write that proves that move, by a person, by the daemon for a person who
// asked (the approval write the outbox matched to the person's current approval of the root's
// primary spec), or by the controller for a child. A retitle, label or other edit while at todo is
// none. The native custody write clears a stop only on such a move, and the workflow re-enters a
// child on it though the record already shows todo, so a stop the custody write clears re-enters.
func TodoMoveClearsStop(issue record.Issue, fact intake.DispatchIssue) bool {
	return fact.Status == "todo" && !fact.Observed && fact.OutdatedBy == 0 && !staleOwnEcho(fact) &&
		(fact.StatusChanged || statusMoved(&issue, fact)) &&
		(fact.DispatchUser() != "" || fact.PersonAskedOwnStatus() || !claim.IsTreeRoot(issue.Key, issue.Tree) && controllerStatusWrite(fact))
}

// ControllerMovesToTodo reports whether the project's controller moved the issue to todo.
func ControllerMovesToTodo(fact intake.DispatchIssue) bool {
	return fact.Status == "todo" && fact.StatusChanged && controllerStatusWrite(fact)
}

// authorizedStoppedTodo is a todo that clears a stop: an authorized move back to todo of a stopped
// issue. The status-move clause is the same for each mover, so a person's edit that only carries an
// earlier move's status and sequence stays refused.
func authorizedStoppedTodo(issue record.Issue, fact intake.DispatchIssue) bool {
	return issue.StoppedBy != "" && TodoMoveClearsStop(issue, fact)
}

// StoppedTodoEvent identifies a decoded Dispatch event of a stopped issue that resumes it when its
// handlers apply it: the event shows its own status change, so no earlier move stands in for it.
func StoppedTodoEvent(issue record.Issue, fact intake.DispatchIssue) bool {
	return fact.StatusChanged && authorizedStoppedTodo(issue, fact)
}

// listedTodoTaken says the workflow takes an event the record already passed as the issue's own
// authorized move back to todo, which a listing recorded while a stop held the issue: the custody
// write of this fact cleared the stop on it, and no handler applied an event at or after it before.
// For a root it also takes a todo older than the record: a first listing that proves no move records
// the root's todo at the listing's own sequence, past the todo whose event has not arrived yet, and
// that todo still resumes the root once (INFRA-3570 R36). Admission then keeps what the listing
// recorded after the todo.
func listedTodoTaken(ctx context.Context, issue record.Issue, fact intake.DispatchIssue) bool {
	move := fact
	move.StatusChanged = fact.StatusChanged || fact.StatusMoveSeq == fact.Seq
	listed := fact.Seq == issue.LastDispatchSeq || fact.Seq > 0 && fact.Seq < issue.LastDispatchSeq && claim.IsTreeRoot(issue.Key, issue.Tree)
	return !fact.Listed && listed && issue.DispatchStatus == fact.Status &&
		issue.StoppedBy == "" && record.StopResumedInFact(ctx, fact.Key) &&
		TodoMoveClearsStop(issue, move) && record.FirstDispatchEventAt(ctx, fact.Key, fact.Seq)
}

// stopSeq is the Dispatch sequence of the issue's own status event that a person's or the
// controller's stop applies: the by_seq Dispatch's notice of that stop carries to each open
// descendant. A listing and the daemon's own write prove it as StatusMoveSeq; an event that shows
// its own status change is that event. Zero where the fact proves neither.
func stopSeq(fact intake.DispatchIssue) int64 {
	if fact.StatusMoveSeq > 0 && fact.StatusMoveSeq <= fact.Seq {
		return fact.StatusMoveSeq
	}
	if fact.StatusChanged && !fact.Observed {
		return fact.Seq
	}
	return 0
}

// labelStopSeq is the sequence of the event that removed the issue's label: a delivered event that
// first shows the label gone. A listing does not say which event removed it.
func labelStopSeq(fact intake.DispatchIssue) int64 {
	if fact.Observed {
		return 0
	}
	return fact.Seq
}

func (e *Engine) verificationPark(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if issue.Phase != phase.Verifying {
		return false, nil
	}
	switch {
	case controllerStatusWrite(fact) && (fact.Status == "backlog" || fact.Status == "icebox"):
		// A controller's park carried to a root its own park already holds keeps that stop. A park
		// the record has not taken (a second park after a todo the record missed) is a new stop, and
		// it ends work that started after the todo. So is a park whose write also takes the legion
		// label away (R36).
		if record.VerificationParked(issue) && ParkCarried(issue, fact) && (fact.HandedOver || !issue.HandedOver) {
			issue.Status = fact.Status
			return true, e.keepStatus(ctx, tx, issue, fact)
		}
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return false, err
		}
		if err := e.store.EndFlowRun(ctx, tx, issue, e.now(), fact.Status); err != nil {
			return false, err
		}
		issue.Status = fact.Status
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: record.StopBacklog, BySeq: stopSeq(fact)}
		if won, err := e.fenceStop(ctx, tx, issue.Key, in); err != nil || !won {
			return err == nil, err
		}
		_, err := e.ApplyStop(ctx, tx, issue, in)
		return true, err
	case resumesPark(issue, fact):
		issue.Status = fact.Status
		if status := PhaseStatus(phase.Verifying); fact.Status == "todo" && status != "" {
			issue.Status = status
		}
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		if err := e.store.OpenFlowRun(ctx, tx, issue, e.now(), "resume", false); err != nil {
			return false, err
		}
		return true, e.resumeChecks(ctx, tx, issue)
	}
	return false, nil
}

// managingParentPark takes the park Dispatch verified for the child's current managing parent
// (R35), which it commits as the child's move to backlog. The child leaves the workflow as it does
// for any backlog, and R36's stop holds the open issues beneath it in this project, as Dispatch's
// fan-out holds those in other projects. The child itself takes no mark: its managing parent may
// resume the child it parked, which a mark refuses (api rerunChild, CHILD_STOPPED). That resume
// clears no mark beneath the child (R36: a parent resume does not resume its descendants).
func (e *Engine) managingParentPark(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !fact.ManagingParentPark || fact.Status != "backlog" || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: record.StopBacklog, BySeq: stopSeq(fact),
		LeaveStatus: fact.Status, SparesIssue: true}
	if won, err := e.fenceStop(ctx, tx, issue.Key, in); err != nil || !won {
		return err == nil, err
	}
	if _, err := e.ApplyStop(ctx, tx, issue, in); err != nil {
		return false, err
	}
	return true, e.leave(ctx, tx, issue, fact.Status, movedBy(fact))
}

func resumesPark(issue record.Issue, fact intake.DispatchIssue) bool {
	return record.VerificationParked(issue) && fact.Status != "" && !record.OutOfWorkflow(fact.Status)
}

func parkedVerificationRoot(issue record.Issue) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) && record.VerificationParked(issue)
}

func personMovesToTodo(issue record.Issue, fact intake.DispatchIssue) bool {
	return fact.Status == "todo" && fact.DispatchUser() != "" && (fact.StatusChanged || statusMoved(&issue, fact))
}

func (e *Engine) sessionStatusWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue, resumed bool) (bool, error) {
	if fact.ActorSession == "" || record.OutOfWorkflow(fact.Status) || resumed || todoOnDoneChild(issue, fact) {
		return false, nil
	}
	agent, err := e.store.SessionClaimsTree(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil {
		return false, err
	}
	if !agent {
		if resumesPark(issue, fact) {
			return false, nil
		}
		waiting := claim.IsTreeRoot(issue.Key, issue.Tree) && issue.AwaitingPerson() && !issue.Lingers()
		if admitted, err := record.TreeRunning(ctx, e.store, tx, issue, e.cfg.Steps); err != nil || !admitted && !waiting {
			return false, err
		}
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a session wrote a status on a running issue; Dispatch's status stands and the run goes on", "issue", issue.Key,
		"session", fact.ActorSession, "claims_tree", agent, "wrote", fact.Status, "phase", issue.Phase)
	return true, nil
}

func todoOnDoneChild(issue record.Issue, fact intake.DispatchIssue) bool {
	return fact.Status == "todo" && issue.Phase == phase.Done && !claim.IsTreeRoot(issue.Key, issue.Tree)
}

func (e *Engine) observedIssue(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (record.Issue, error) {
	ancestry, err := e.Ancestry(ctx, tx, issue, fact.Ancestry)
	if err != nil {
		return issue, err
	}
	issue.Title, issue.Rank, issue.Parent, issue.LastDispatchSeq = fact.Title, fact.Rank, record.ParentOf(fact.Parent), fact.Seq
	issue.ShowPriority(fact.Priority, fact.Resolved, fact.Seq)
	issue.HandedOver, issue.DispatchStatus, issue.Ancestry = fact.HandedOver, fact.Status, ancestry
	if move := fact.TodoMove(); move > 0 {
		issue.TodoMoveSeq = move
	}
	return issue, nil
}

func (e *Engine) keepStatus(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	return e.WriteIssue(ctx, tx, observed)
}

func statusMoved(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.StatusMoveSeq > 0 && fact.StatusMoveSeq <= fact.Seq && !recorded.Outdates(record.EventSeq, fact.StatusMoveSeq)
}

func staleOwnEcho(fact intake.DispatchIssue) bool {
	if !fact.DaemonActor || fact.StatusMoveSeq != 0 || fact.Status == record.DoneStatus {
		return false
	}
	if record.ArchitectDisplayStatus(fact.Status) {
		return true
	}
	for _, status := range phaseStatus {
		if status != "" && status == fact.Status {
			return true
		}
	}
	return false
}

func (e *Engine) rejectStaleHandover(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !fact.DaemonActor || !fact.HandedOver || fact.Status != "todo" {
		return false, nil
	}
	handover, err := e.store.Handover(ctx, tx, issue.Key)
	if err != nil || handover == nil {
		return false, err
	}
	root, err := e.store.Issue(ctx, tx, handover.Tree)
	if err != nil {
		return false, err
	}
	if !handover.Cancelled && issue.Tree == handover.Tree && root != nil && root.LingersAt(handover.Generation) {
		return false, nil
	}
	if err := e.store.DeleteHandover(ctx, tx, issue.Key); err != nil {
		return false, err
	}
	if !issue.Outdates(record.EventSeq, fact.Seq) {
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: rejected stale hand-over event", "issue", issue.Key, "tree", handover.Tree, "linger", handover.Generation)
	return true, nil
}

// ParkCarried reports whether fact carries a parked status (intake.TaskIssueParked) to an issue whose
// record already stands at a parked status, as does the record's copy of Dispatch's status: an edit
// with no status change, or a move between two parked statuses. Dispatch's stop rule stops work only
// at a move into a parked status from a status outside them (api/core issue_stop_fanout.go
// stopCauseOf), so such a fact makes no new stop: it keeps whatever stop holds the issue, with its
// actor, its stop sequence and the stops seen beneath it, and ends no work that started after that
// stop. Where the daemon read that move from the issue's event log (fact.ParkSeq), the fact is
// carried only if the record has seen that move: a move into the parked statuses after the record's
// own sequence, such as a park after a move to todo the record missed, is a new stop, though the
// record's copy of Dispatch's status is parked.
func ParkCarried(issue record.Issue, fact intake.DispatchIssue) bool {
	return intake.TaskIssueParked(fact.Status) && intake.TaskIssueParked(issue.Status) && intake.TaskIssueParked(issue.DispatchStatus) &&
		fact.ParkSeq <= issue.LastDispatchSeq
}

// ParkNotTaken reports whether fact proves, from the issue's event log (fact.ParkSeq), a move into a
// parked status from a status outside them that the record has not taken: one after the record's own
// sequence, or one the record's copy of Dispatch's status shows while the issue still runs. Such a
// fact is a stop though the record already shows its status. A verification park counts only a move
// after the record's own sequence: a controller's second park after a todo the record missed.
func ParkNotTaken(issue record.Issue, fact intake.DispatchIssue) bool {
	return intake.TaskIssueParked(fact.Status) && fact.ParkSeq > 0 &&
		(fact.ParkSeq > issue.LastDispatchSeq || !record.VerificationParked(issue) && !intake.TaskIssueParked(issue.Status))
}

// ClosedHere says whether this daemon records the issue closed with its run ended: done, at done,
// and not a root whose tree still lingers.
func ClosedHere(issue record.Issue) bool {
	return issue.Phase == phase.Done && issue.Status == record.DoneStatus && !issue.Lingers()
}

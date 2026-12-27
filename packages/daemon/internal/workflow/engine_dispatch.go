package workflow

import (
	"context"
	"fmt"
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
	if issue == nil {
		if fact.OutdatedBy != 0 {
			return intake.Result{}, nil
		}
		return e.recordChildUnderLiveTree(ctx, tx, fact)
	}
	if e.TaskRootStatusWaitsForHistory(*issue, fact) ||
		e.NeedsTaskRootReopen(*issue) && fact.Status != record.DoneStatus && !intake.TaskRootReopened(ctx, fact.Key, fact.Seq) {
		return intake.Result{}, nil
	}
	if !issue.Outdates(record.EventSeq, fact.Seq) {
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
		if err := e.tellReparented(ctx, tx, issue, fact); err != nil {
			return intake.Result{}, err
		}
	}
	if consumed, err := e.rejectStaleHandover(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
	}
	if issue.Outdates(record.EventSeq, fact.Seq) {
		return intake.Result{}, nil
	}
	if !fact.DaemonActor && !fact.ResolvedOnly {
		if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
			return intake.Result{}, err
		}
		// Only a status move takes a child closed on its checks back into its work. A title or a
		// rank edit of a person is a fact of a person too, and it moves nothing: stamping it would
		// put the parent back into awaiting_children, give up its slot and stop the phase it runs,
		// until Dispatch's close arrives, and without bound where Dispatch refuses the close. The
		// event's own changed list says it, and only it: the status a person's round trip applies
		// and the status the child ended in are the same word, and the status Dispatch shows lags
		// behind the status the child ended in while the daemon's own write waits for its echo,
		// so neither comparison can stand in for the list.
		if fact.StatusChanged {
			if err := e.markPersonMovePastClose(ctx, tx, issue, fact); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if fact.LinksKnown {
		moved, err := e.takeLinks(ctx, tx, *issue, fact.Links)
		if err != nil || moved {
			return intake.Result{}, err
		}
		if issue, err = e.store.Issue(ctx, tx, fact.Key); err != nil || issue == nil {
			return intake.Result{}, err
		}
	}
	if issue.Phase == phase.Verifying && fact.Type == "issue.closed" && fact.Status == record.DoneStatus &&
		fact.VerifiedCloseAt == nil && fact.DispatchUser() == "" && (fact.ActorSession != "" || fact.DaemonActor) {
		heads, err := e.store.CarriedUnmergedHeads(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return intake.Result{}, err
		}
		if len(heads) != 0 {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
	}
	taskClose := e.taskSynchronize && fact.Type == "issue.closed" && fact.Status == record.DoneStatus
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
	if left, err := e.labelRemoved(ctx, tx, *issue, fact); err != nil || left {
		return intake.Result{}, err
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
	if !e.taskSynchronize && issue.StoppedBy != "" && fact.Status == "todo" &&
		fact.StatusChanged && !fact.Observed && fact.OutdatedBy == 0 && statusMoved(issue, fact) && !staleOwnEcho(fact) &&
		(fact.DispatchUser() != "" || !claim.IsTreeRoot(issue.Key, issue.Tree) && controllerStatusWrite(fact)) {
		if _, err := e.store.ResumeStopped(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		issue.StoppedBy = ""
	}
	closedAgain := fact.Status == issue.Status && fact.Status == record.DoneStatus && issue.Phase == phase.Done &&
		fact.Status != issue.DispatchStatus && !fact.DaemonActor
	if fact.Status == issue.Status && !closedAgain {
		if parkedVerificationRoot(*issue) && fact.Status != issue.DispatchStatus {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		return intake.Result{}, nil
	}
<<<<<<< HEAD
	if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) && !(parkedVerificationRoot(*issue) && personMovesToTodo(*issue, fact)) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
||||||| merged common ancestors
	if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
<<<<<<<<< Temporary merge branch 1
	if echoUnderClose(issue, fact) {
||||||||| cd97440ff9a
	if closeRootWriteAhead(issue, fact) && !controllerStatusWrite(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if echoUnderClose(issue, fact) {
=========
	if closeRootWriteAhead(issue, fact) && !controllerStatusWrite(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
=======
	if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
>>>>>>> d4c493a1
	if staleOwnEcho(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if kept, err := e.sessionStatusWrite(ctx, tx, *issue, fact); err != nil || kept {
		return intake.Result{}, err
	}
	if taken, err := e.verificationPark(ctx, tx, *issue, fact); err != nil || taken {
		return intake.Result{}, err
	}
	if record.OutOfWorkflow(fact.Status) {
<<<<<<< HEAD
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
||||||| merged common ancestors
		if issue.Phase == phase.Done {
			if kept, err := e.closedHistoryMove(ctx, tx, *issue, fact); err != nil || kept {
				return intake.Result{}, err
			}
		}
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
=======
		if issue.Phase == phase.Done {
			if kept, err := e.closedHistoryMove(ctx, tx, *issue, fact); err != nil || kept {
				return intake.Result{}, err
			}
		}
		ownClose := fact.Status == record.DoneStatus && fact.DaemonActor
		drop := e.store.DropStatusWrites
		if ownClose {
			drop = e.store.DropStatusWritesBesideClose
		}
		if err := drop(ctx, tx, issue.Key); err != nil {
>>>>>>> d4c493a1
			return intake.Result{}, err
		}
<<<<<<< HEAD
		if fact.Status == record.DoneStatus && closedAgain {
			return intake.Result{}, nil
||||||| merged common ancestors
		if fact.Status == record.DoneStatus {
			switch {
			case issue.Phase == phase.Verifying || record.OnNextChange(*issue):
				if err := e.personClosedPast(ctx, tx, issue, fact.DispatchUser()); err != nil {
					return intake.Result{}, err
				}
			case issue.Phase == phase.Done:
				if err := e.doneOnClosed(ctx, tx, *issue, fact.DispatchUser()); err != nil {
					return intake.Result{}, err
				}
			}
			if closedAgain {
				return intake.Result{}, nil
			}
=======
		if fact.Status == record.DoneStatus && !ownClose {
			switch {
			case issue.Phase == phase.Verifying || record.OnNextChange(*issue):
				if err := e.personClosedPast(ctx, tx, issue, fact); err != nil {
					return intake.Result{}, err
				}
			case issue.Phase == phase.Done:
				if err := e.doneOnClosed(ctx, tx, *issue, fact); err != nil {
					return intake.Result{}, err
				}
			}
			if closedAgain {
				return intake.Result{}, nil
			}
>>>>>>> d4c493a1
		}
		if !ownClose {
			return intake.Result{}, e.leave(ctx, tx, *issue, fact.Status, movedBy(fact))
		}
		left := *issue
<<<<<<< HEAD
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
			if record.VerificationParked(*issue) {
				if err := e.resumeChecks(ctx, tx, left); err != nil {
					return intake.Result{}, err
				}
			}
||||||| merged common ancestors
		if fact.Status == record.DoneStatus {
			left.Status = fact.Status
			if err := e.WriteIssue(ctx, tx, left); err != nil {
				return intake.Result{}, err
			}
=======
		left.Status = fact.Status
		lingered, err := closedInLinger(left)
		if err != nil {
			return intake.Result{}, err
		}
		if lingered {
			e.logOnCommit(ctx, "workflow: Dispatch closed a lingering tree's member that closed on its checks; it already ended there",
				"issue", issue.Key, "tree", issue.Tree, "sequence", fact.Seq)
			return intake.Result{}, e.keepStatus(ctx, tx, left, fact)
		}
		if err := e.closeStoredWait(ctx, tx, &left); err != nil {
			return intake.Result{}, err
		}
		if err := e.WriteIssue(ctx, tx, left); err != nil {
			return intake.Result{}, err
>>>>>>> d4c493a1
		}
		var kept []claim.Token
		if verifiedTaskRootClose && len(fact.TaskCloseRetros) > 0 {
			kept, err = taskCloseRetroClaims(ctx, tx, left, fact.TaskCloseRetros)
			if err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.leave(ctx, tx, left, fact.Status, movedBy(fact), kept...)
	}
	if fact.Status == "todo" && claim.IsTreeRoot(issue.Key, issue.Tree) && !issue.Readmittable() && record.HeldFor(*issue, record.HoldTaskStopped) {
		return intake.Result{}, e.releaseStoppedRoot(ctx, tx, *issue, fact)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return intake.Result{}, e.ReenterChild(ctx, tx, *issue, fact)
	}
	return intake.Result{}, nil
}

func (e *Engine) recordManualRootClose(ctx context.Context, tx pgx.Tx, issue, person string) error {
	ended, retained, err := e.store.CloseDefectsByPerson(ctx, tx, issue, person, e.now())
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

// labelRemoved stops an issue whose legion label a person removed. Dispatch sends the issue with
// handed_over false where it stood handed over, and the issue is still in the workflow, so the
// removal is a stop of the same shape as a backlog move: it takes the leave of the labelRemovedLeave
// status, which reaches the members and the trees beneath and releases each agent's process.
//
// A tree root the admission still has in its waiting line is left to the admission, which drops an
// unlabelled root from the line by itself. A root whose tree has run is stopped here: leaving that
// one to the admission would leave its running agents going, which is what the stop exists to end.
func (e *Engine) labelRemoved(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !issue.HandedOver || fact.HandedOver || !record.InWorkflow(issue) {
		return false, nil
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		lifecycle, gate, err := record.RootFacts(ctx, e.store, tx, issue, e.cfg.Steps)
		if err != nil {
			return false, err
		}
		if record.QueuedRoot(issue, lifecycle, gate) {
			return false, nil
		}
	}
	return true, e.leave(ctx, tx, issue, labelRemovedLeave, movedBy(fact))
}

func runsNextChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && record.InWorkflow(issue) && issue.Phase != phase.Held && issue.Phase != phase.Verifying
}

func closedInLinger(issue record.Issue) (bool, error) {
	if issue.Phase != phase.Done || issue.ClosedOnChecksAt == nil {
		return false, nil
	}
	stored, err := storedWaitOf(issue)
	if err != nil {
		return false, err
	}
	return stored.ClosedInLinger != nil, nil
}

// MarkPersonMovePastClose records, in the stored wait of a child the daemon closed on its checks,
// the sequence of a status move that is not the daemon's and that the close did not know about.
// record.ChildOpen reads it: such a child is back in its work, and its parent waits for it again.
// It changes the issue in memory and returns the sequence the close closed at and whether it
// stamped, so that the caller's own write carries the mark: the admission has already changed the
// record it is about to write, and two writes of one record in one pass would drop one of them.
//
// The caller proves the actor, and the actor is known there and nowhere later. A recorded status
// cannot carry it, because the status a person's move applies and the status the child ended in
// are the same word; and Issue.MovedAt cannot, because an admission pass stamps that mark for the
// daemon's own listed echo as well, which a drive of the listing path measures. Both routes reach
// a caller of this with the actor still true: a live event decodes it, and the listed fact carries
// the actor of the newest status change of the issue's event log.
//
// The status the move carries is not read, and must not be: a person's round trip away from the
// status the child ended in and back to it leaves the applied status where it was, and only the
// newest change of the event log reaches this point, so an equality test would drop exactly the
// move this mark exists for. Any move past the close that is not the daemon's counts, which is
// the conservative direction: it holds the parent for one admission pass more, never fewer.
func MarkPersonMovePastClose(issue *record.Issue, seq int64) (int64, bool, error) {
	if issue.ClosedOnChecksAt == nil {
		return 0, false, nil
	}
	stored, err := storedWaitOf(*issue)
	if err != nil {
		return 0, false, err
	}
	if stored.ClosedAtSeq == 0 || seq <= stored.ClosedAtSeq || stored.PersonMovedAtSeq >= seq {
		return stored.ClosedAtSeq, false, nil
	}
	stored.PersonMovedAtSeq = seq
	if err := putStoredWait(issue, stored); err != nil {
		return stored.ClosedAtSeq, false, err
	}
	return stored.ClosedAtSeq, true, nil
}

// markPersonMovePastClose is the Dispatch-event path's own write of that mark: the event decoded
// its actor, and this path holds no other change of the record to write beside it.
func (e *Engine) markPersonMovePastClose(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact intake.DispatchIssue) error {
	closedAtSeq, stamped, err := MarkPersonMovePastClose(issue, fact.Seq)
	if err != nil || !stamped {
		return err
	}
	e.logOnCommit(ctx, "workflow: a move that is not the daemon's reached a child closed on its checks; its parent waits for it again",
		"issue", issue.Key, "sequence", fact.Seq, "closedAtSequence", closedAtSeq, "status", fact.Status, "applied", issue.DispatchStatus)
	return e.WriteIssue(ctx, tx, *issue)
}

func (e *Engine) closeStoredWait(ctx context.Context, tx pgx.Tx, issue *record.Issue) error {
	stored, err := storedWaitOf(*issue)
	if err != nil {
		return err
	}
	if stored.Closed != nil {
		return nil
	}
	closed := e.now()
	stored.Closed = &closed
	if err := putStoredWait(issue, stored); err != nil {
		return err
	}
	return e.publishWait(ctx, tx, *issue)
}

func (e *Engine) keepNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	e.logOnCommit(ctx, "workflow: a todo on a child whose next change runs keeps that change", "issue", issue.Key,
		"generation", issue.Generation, "phase", issue.Phase, "status", issue.Status, "sequence", fact.Seq)
	return e.keepStatus(ctx, tx, issue, fact)
}

func controllerStatusWrite(fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Requester == claim.RoleController
}

func (e *Engine) verificationPark(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if issue.Phase != phase.Verifying {
		return false, nil
	}
	switch {
	case controllerStatusWrite(fact) && (fact.Status == "backlog" || fact.Status == "icebox"):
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
		// The park takes the same stop as every other, rather than ending the claims itself: it
		// releases the processes, and it marks the issue, so a later stop of an issue above this
		// one finds it already marked and does not reach its checker a second time. What stays the
		// park's own is above: the queued status writes are dropped, the flow run ends with the
		// park status, and the status is kept, so the issue still reads as parked, not as left.
		return true, e.ApplyStop(ctx, tx, issue, record.StopInput{Issue: issue.Key, By: movedBy(fact), Cause: record.StopBacklog})
	case resumesPark(issue, fact):
		if parkedVerificationRoot(issue) && !personMovesToTodo(issue, fact) {
			return true, e.keepStatus(ctx, tx, issue, fact)
		}
		issue.Status = fact.Status
		if fact.Status == "todo" {
			issue.Status = PhaseStatus(phase.Verifying)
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

func resumesPark(issue record.Issue, fact intake.DispatchIssue) bool {
	return record.VerificationParked(issue) && fact.Status != "" && !record.OutOfWorkflow(fact.Status)
}

func parkedVerificationRoot(issue record.Issue) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) && record.VerificationParked(issue)
}

func personMovesToTodo(issue record.Issue, fact intake.DispatchIssue) bool {
	return fact.Status == "todo" && fact.DispatchUser() != "" && (fact.StatusChanged || statusMoved(&issue, fact))
}

func (e *Engine) sessionStatusWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.ActorSession == "" || record.OutOfWorkflow(fact.Status) || parkedVerificationRoot(issue) {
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

func (e *Engine) observedIssue(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (record.Issue, error) {
	ancestry, err := e.Ancestry(ctx, tx, issue, fact.Ancestry)
	if err != nil {
		return issue, err
	}
	issue.Title, issue.Rank, issue.Priority, issue.Resolved, issue.Parent, issue.LastDispatchSeq = fact.Title, fact.Rank, fact.Priority, fact.Resolved, record.ParentOf(fact.Parent), fact.Seq
	issue.HandedOver, issue.DispatchStatus, issue.Ancestry = fact.HandedOver, fact.Status, ancestry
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

package workflow

import (
	"context"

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
	cancelledAt := max(fact.FoldedCloseSeq, fact.CancelledCloseSeq)
	cancelled := fact.Status == record.DoneStatus && fact.Parent != "" && cancelledAt > 0 && cancelledAt <= fact.Seq
	if issue == nil {
		if fact.OutdatedBy != 0 {
			return intake.Result{}, nil
		}
		if cancelled {
			return intake.Result{}, e.wakeParentOfCancelledChild(ctx, tx, fact.Parent)
		}
		return e.recordChildUnderLiveTree(ctx, tx, fact)
	}
	if !cancelled && (e.TaskRootStatusWaitsForHistory(*issue, fact) ||
		e.NeedsTaskRootReopen(*issue) && fact.Status != record.DoneStatus && !intake.TaskRootReopened(ctx, fact.Key, fact.Seq)) {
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
	}
	if err := e.askAncestorsReadOnShownChange(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	if cancelled {
		if issue.Outdates(record.EventSeq, cancelledAt) {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		if fact.LinksKnown {
			if _, err := e.takeLinks(ctx, tx, *issue, fact.Links, false, true); err != nil {
				return intake.Result{}, err
			}
		}
		if err := e.wakeParentOfCancelledChild(ctx, tx, fact.Parent); err != nil {
			return intake.Result{}, err
		}
		fact.FoldedCloseSeq = cancelledAt
		return intake.Result{}, e.leaveFoldedChild(ctx, tx, *issue, fact)
	}
	if err := e.pendingRequestEvent(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	if fact.LinksKnown {
		moved, err := e.takeLinks(ctx, tx, *issue, fact.Links, true, false)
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
	taskRootClose := e.taskSynchronize && claim.IsTreeRoot(issue.Key, issue.Tree) && fact.Type == "issue.closed" && fact.Status == record.DoneStatus
	verifiedTaskRootClose := taskRootClose && fact.VerifiedCloseAt != nil
	if taskRootClose && (verifiedTaskRootClose || issue.ClosedOnChecksAt != nil) {
		issue.ClosedOnChecksAt = fact.VerifiedCloseAt
		if verifiedTaskRootClose && (issue.Phase == phase.Verifying || record.OnNextChange(*issue)) {
			wait, err := storedWaitOf(*issue)
			if err != nil {
				return intake.Result{}, err
			}
			wait.Closed = fact.VerifiedCloseAt
			if err := putStoredWait(issue, wait); err != nil {
				return intake.Result{}, err
			}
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
	if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) && !(parkedVerificationRoot(*issue) && personMovesToTodo(*issue, fact)) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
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
		if issue.Phase == phase.Done {
			if kept, err := e.closedHistoryMove(ctx, tx, *issue, fact); err != nil || kept {
				return intake.Result{}, err
			}
		}
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		if fact.Status == record.DoneStatus && !verifiedTaskRootClose {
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
		}
		left := *issue
		if fact.Status == record.DoneStatus {
			left.Status = fact.Status
			if err := e.WriteIssue(ctx, tx, left); err != nil {
				return intake.Result{}, err
			}
			if record.VerificationParked(*issue) {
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
		return intake.Result{}, e.leave(ctx, tx, left, fact.Status, movedBy(fact), kept...)
	}
	if fact.Status == "todo" && (issue.Phase == phase.Verifying || issue.Phase == phase.Done) {
		if placed, err := e.requestDoor(ctx, tx, *issue, fact); err != nil || placed {
			return intake.Result{}, err
		}
	}
	if fact.Status == "todo" && claim.IsTreeRoot(issue.Key, issue.Tree) && !issue.Readmittable() && record.HeldFor(*issue, record.HoldTaskStopped) {
		return intake.Result{}, e.releaseStoppedRoot(ctx, tx, *issue, fact)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return intake.Result{}, e.ReenterChild(ctx, tx, *issue, fact)
	}
	return intake.Result{}, nil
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
		if err := e.resumeChecks(ctx, tx, issue); err != nil {
			return false, err
		}
		return true, e.askCloseRead(ctx, tx, issue)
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

func (e *Engine) askAncestorsReadOnShownChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	recordedParent := ""
	if issue.Parent != nil {
		recordedParent = *issue.Parent
	}
	if fact.Status != issue.DispatchStatus || fact.Parent != recordedParent {
		return e.askAncestorsRead(ctx, tx, issue)
	}
	return nil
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

func (e *Engine) wakeParentOfCancelledChild(ctx context.Context, tx pgx.Tx, parentKey string) error {
	parent, err := e.store.Issue(ctx, tx, parentKey)
	if err != nil || parent == nil {
		return err
	}
	if parent.Phase == phase.Verifying {
		if err := e.askCloseRead(ctx, tx, *parent); err != nil {
			return err
		}
	}
	return e.askAncestorsRead(ctx, tx, *parent)
}

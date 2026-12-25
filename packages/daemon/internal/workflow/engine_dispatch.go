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
	if err := e.retireSupersededSetBacks(ctx, tx, fact); err != nil {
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
	if consumed, err := e.ownNextChangeWrite(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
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
	if err := e.pendingRequestEvent(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	if fact.LinksKnown {
		moved, err := e.takeLinks(ctx, tx, *issue, fact.Links, true)
		if err != nil || moved {
			return intake.Result{}, err
		}
		if issue, err = e.store.Issue(ctx, tx, fact.Key); err != nil || issue == nil {
			return intake.Result{}, err
		}
	}
	if issue.StoppedBy != "" && ownStatusMove(issue, fact) {
		if err := e.store.ClearStopped(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "workflow: a move of an issue's own status ends the stop that held it", "issue", issue.Key,
			"stopped_by", issue.StoppedBy, "status", fact.Status, "by", movedBy(fact))
		issue.StoppedBy = ""
	}
	off := labelRemoved(*issue, fact)
	closedAgain := !off && fact.Status == issue.Status && fact.Status == record.DoneStatus && issue.Phase == phase.Done &&
		fact.Status != issue.DispatchStatus && !fact.DaemonActor
	if !off {
		if fact.Status == issue.Status && !closedAgain {
			return intake.Result{}, nil
		}
		if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		if closeRootWriteAhead(issue, fact) && !controllerStatusWrite(fact) {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		if echoUnderClose(issue, fact) {
			return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
		}
		if setBack, err := e.closeWaitDoor(ctx, tx, *issue, fact); err != nil || setBack {
			return intake.Result{}, err
		}
		if taken, err := e.verificationPark(ctx, tx, *issue, fact); err != nil || taken {
			return intake.Result{}, err
		}
	} else {
		fact.Status = labelRemovedLeave
	}
	if off || record.OutOfWorkflow(fact.Status) {
		if !off && issue.Phase == phase.Done {
			if kept, err := e.closedHistoryMove(ctx, tx, *issue, fact); err != nil || kept {
				return intake.Result{}, err
			}
		}
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		actor := movedBy(fact)
		if fact.Status == record.DoneStatus {
			switch {
			case issue.Phase == phase.Verifying || record.OnNextChange(*issue):
				if err := e.closedBeforeChecks(ctx, tx, issue, actor, fact.DispatchUser()); err != nil {
					return intake.Result{}, err
				}
			case issue.Phase == phase.Done:
				if err := e.doneOnClosed(ctx, tx, *issue, actor, fact.DispatchUser()); err != nil {
					return intake.Result{}, err
				}
			}
			if closedAgain {
				return intake.Result{}, nil
			}
		}
		return intake.Result{}, e.leave(ctx, tx, *issue, fact.Status, actor)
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

func runsNextChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && record.InWorkflow(issue) && issue.Phase != phase.Held && issue.Phase != phase.Verifying
}

func labelRemoved(issue record.Issue, fact intake.DispatchIssue) bool {
	if !issue.HandedOver || fact.HandedOver {
		return false
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if issue.TreeLeft() {
			return true
		}
		if issue.Phase == phase.Admitted {
			return false
		}
	}
	return record.InWorkflow(issue) && !record.OutOfWorkflow(fact.Status)
}

func personsMove(fact intake.DispatchIssue) bool {
	return fact.ActorSession == "" && (!fact.DaemonActor || fact.Requester == record.RequesterPerson)
}

func ownStatusMove(issue *record.Issue, fact intake.DispatchIssue) bool {
	return (fact.Status != issue.DispatchStatus || statusMoved(issue, fact)) && (personsMove(fact) || controllerStatusWrite(fact))
}

func (e *Engine) keepNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	e.logOnCommit(ctx, "workflow: a todo on a child whose next change runs keeps that change; the daemon re-asserts its status", "issue", issue.Key,
		"generation", issue.Generation, "phase", issue.Phase, "status", issue.Status, "sequence", fact.Seq)
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq))
}

func (e *Engine) retireSupersededSetBacks(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	if !fact.StatusChanged || fact.DaemonActor {
		return nil
	}
	superseded, err := record.SupersededSetBacks(ctx, e.store, tx, fact.Key, fact.Seq)
	if err != nil || len(superseded) == 0 {
		return err
	}
	if err := e.store.DropOutboxRows(ctx, tx, superseded); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a status change retired the set-backs of writes before it, which it supersedes",
		"issue", fact.Key, "seq", fact.Seq, "status", fact.Status, "rows", superseded)
	return nil
}

func (e *Engine) closeWaitDoor(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	controller := controllerStatusWrite(fact)
	if !record.OutOfWorkflow(fact.Status) || (controller && fact.Status != record.DoneStatus) || (!controller && fact.ActorSession == "") {
		return false, nil
	}
	waits := issue.Phase == phase.Verifying || record.OnNextChange(issue)
	if !waits && controller && fact.Status == record.DoneStatus {
		var err error
		waits, err = e.mergedThisGeneration(ctx, tx, issue)
		if err != nil {
			return false, err
		}
	}
	if !waits {
		return false, nil
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	return true, e.setBackAndJudge(ctx, tx, issue.Key, fact)
}

func controllerStatusWrite(fact intake.DispatchIssue) bool {
	return fact.Requester == claim.RoleController
}

func (e *Engine) verificationPark(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if issue.Phase != phase.Verifying {
		return false, nil
	}
	root := claim.IsTreeRoot(issue.Key, issue.Tree)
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
		if err := e.everyClaimReleasing(ctx, tx, issue, "end_session", true, true, leftReason(issue.Key, fact.Status)); err != nil {
			return false, err
		}
		return true, e.stopUnder(ctx, tx, issue, fact.Status, movedBy(fact), true)
	case record.VerificationParked(issue) && fact.Status == "todo" && root && fact.ActorSession != "":
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		return true, e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq))
	case record.VerificationParked(issue) && fact.Status == "todo" && (!root || fact.ActorSession == ""):
		issue.Status = PhaseStatus(phase.Verifying)
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		if err := e.store.OpenFlowRun(ctx, tx, issue, e.now(), "resume", false); err != nil {
			return false, err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
			return false, err
		}
		if err := e.resumeChecks(ctx, tx, issue); err != nil {
			return false, err
		}
		return true, e.askCloseRead(ctx, tx, issue)
	}
	return false, nil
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

func echoUnderClose(recorded *record.Issue, fact intake.DispatchIssue) bool {
	if !fact.DaemonActor || fact.StatusMoveSeq != 0 || recorded == nil || recorded.Phase != phase.Done || recorded.Status != record.DoneStatus || fact.Status == record.DoneStatus {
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
	if !handover.Cancelled && issue.Tree == handover.Tree && root != nil && root.TreeLeftAt(handover.Generation) {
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
	if issue.Status != fact.Status {
		if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: rejected stale hand-over event", "issue", issue.Key, "tree", handover.Tree, "linger", handover.Generation)
	return true, nil
}

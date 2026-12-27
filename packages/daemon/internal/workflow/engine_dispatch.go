package workflow

import (
	"context"
	"fmt"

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
	listedResume := fact.Seq == issue.LastDispatchSeq && issue.DispatchStatus == fact.Status &&
		authorizedStoppedTodo(*issue, fact, fact.StatusChanged || fact.StatusMoveSeq == fact.Seq) &&
		record.FirstDispatchEventAt(ctx, fact.Key, fact.Seq)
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
	if issue.Outdates(record.EventSeq, fact.Seq) && !listedResume {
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
	if left, err := e.labelRemoved(ctx, tx, *issue, fact); err != nil || left {
		return intake.Result{}, err
	}
	resumed, err := e.resumeStopped(ctx, tx, *issue, fact, listedResume)
	if err != nil {
		return intake.Result{}, err
	}
	if resumed {
		issue.StoppedBy = ""
	} else if issue.StoppedBy != "" && fact.Status != "" && !record.OutOfWorkflow(fact.Status) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	closedAgain := fact.Status == issue.Status && fact.Status == record.DoneStatus && issue.Phase == phase.Done &&
		fact.Status != issue.DispatchStatus && !fact.DaemonActor
	if !resumed && fact.Status == issue.Status && !closedAgain {
		return intake.Result{}, nil
	}
	if !resumed && fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if closeRootWriteAhead(issue, fact) && !controllerStatusWrite(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if staleOwnEcho(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if setBack, err := e.closeWaitDoor(ctx, tx, *issue, fact); err != nil || setBack {
		return intake.Result{}, err
	}
	if reasserted, err := e.sessionStatusWrite(ctx, tx, *issue, fact); err != nil || reasserted {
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
		}
		return intake.Result{}, e.leaveHolding(ctx, tx, *issue, fact.Status, movedBy(fact), stopHolds(fact))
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
	if listedResume && resumed {
		runs, err := factRunsOf(ctx)
		if err != nil {
			return intake.Result{}, err
		}
		runs.listedResumeIssue, runs.listedResumeSeq = issue.Key, fact.Seq
	}
	return intake.Result{}, nil
}

// labelRemoved stops an issue whose legion label a person removed. Dispatch sends the issue with
// handed_over false where it stood handed over, so the removal is a stop of the same shape as a
// backlog move: it takes the leave of the labelRemovedLeave status, which reaches the members and
// the trees beneath and releases each agent's process.
//
// A root closed done whose tree still lingers is reached as well, though the root itself is out of
// the workflow: its members can still be running, and ending them is what the stop is for.
//
// A tree root the admission still has in its waiting line is left to the admission, which drops an
// unlabelled root from the line by itself. A root whose tree has run is stopped here: leaving that
// one to the admission would leave its running agents going, which is what the stop exists to end.
func (e *Engine) labelRemoved(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	// Only a person or the project's controller can remove the label, and Dispatch refuses the
	// rest, so a write by any other mover that carries no label is its own writer's status write
	// and not a removal: reading it as one would stop a tree on an agent's own close.
	if !(stopHolds(fact) || fact.LabelSetter == string(claim.RoleController)) || !issue.HandedOver || fact.HandedOver || !record.InWorkflow(issue) && !issue.Lingers() {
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
	return true, e.leaveHolding(ctx, tx, issue, labelRemovedLeave, movedBy(fact), true)
}

// resumeStopped ends the stop that holds this issue, when this issue's own status moves to todo.
// A tree root resumes only on a person's move, since the authority that stopped a tree is the
// person's; an issue below one also resumes on its project's controller's move, which is the
// authority that moves a child. Clearing the mark is all this does: the status the move carries is
// written by the caller that owns that write, so no second writer of issue status appears here.
func (e *Engine) resumeStopped(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue, listedResume bool) (bool, error) {
	if !authorizedStoppedTodo(issue, fact, listedResume || fact.StatusChanged || statusMoved(&issue, fact)) {
		return false, nil
	}
	return true, e.store.ClearStopped(ctx, tx, issue.Key)
}

func authorizedStoppedTodo(issue record.Issue, fact intake.DispatchIssue, moved bool) bool {
	return issue.StoppedBy != "" && fact.Status == "todo" && moved &&
		(fact.PersonActor != "" || !claim.IsTreeRoot(issue.Key, issue.Tree) && controllerStatusWrite(fact))
}

func UnappliedStoppedTodo(issue record.Issue, fact intake.DispatchIssue) bool {
	return authorizedStoppedTodo(issue, fact, statusMoved(&issue, fact))
}

func runsNextChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && record.InWorkflow(issue) && issue.Phase != phase.Held && issue.Phase != phase.Verifying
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
	controller := controllerStatusWrite(fact)
	if !record.OutOfWorkflow(fact.Status) || fact.ActorSession == "" && (!controller || fact.Status != record.DoneStatus) {
		return false, nil
	}
	waits := issue.Phase == phase.Verifying || record.OnNextChange(issue)
	if !waits && fact.Status == record.DoneStatus {
		var err error
		if controller {
			waits, err = e.mergedThisGeneration(ctx, tx, issue)
		} else {
			waits, err = e.closesByChecks(ctx, tx, issue)
		}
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
	return fact.DaemonActor && fact.Requester == claim.RoleController
}

// stopHolds says whether the mover of a leave is one whose stop holds what it reaches: a person, or
// the project's controller. R36 names those two as the writers who can stop an issue, and Dispatch
// refuses the rest; a leave any other mover writes is a park that keeps the runs beneath it.
func stopHolds(fact intake.DispatchIssue) bool {
	return fact.PersonActor != "" || controllerStatusWrite(fact)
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
		return true, e.ApplyStop(ctx, tx, issue, record.StopInput{Issue: issue.Key, By: issue.Key, Cause: record.StopBacklog})
	case resumesPark(issue, fact):
		if fact.Status == "todo" {
			issue.Status = PhaseStatus(phase.Verifying)
			if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
				return false, err
			}
			if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
				return false, err
			}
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

func (e *Engine) sessionStatusWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.ActorSession == "" {
		return false, nil
	}
	agent, err := e.store.SessionClaimsTree(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil {
		return false, err
	}
	if agent {
		if stands, err := e.owningArchitectsMove(ctx, tx, issue, fact); err != nil || stands {
			return false, err
		}
	} else {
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
	e.logOnCommit(ctx, "workflow: a session wrote a lifecycle status; the daemon re-asserts its own", "issue", issue.Key,
		"session", fact.ActorSession, "claims_tree", agent, "wrote", fact.Status, "status", issue.Status)
	if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
		return false, err
	}
	if agent {
		return true, nil
	}
	return true, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "status-reasserted", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("session %s set %s to %s, and the daemon set it back to %s", fact.ActorSession, issue.Key, fact.Status, issue.Status)})
}

func (e *Engine) owningArchitectsMove(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !record.OutOfWorkflow(fact.Status) || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	architect, held, err := e.store.ArchitectIssueOfSession(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil || !held {
		return false, err
	}
	owns, err := e.architectOwns(ctx, tx, issue, architect)
	if err != nil || !owns {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: the owning architect's status on its child stands", "issue", issue.Key,
		"session", fact.ActorSession, "architect", architect, "status", fact.Status)
	return true, nil
}

func (e *Engine) architectOwns(ctx context.Context, tx pgx.Tx, issue record.Issue, architect string) (bool, error) {
	if claim.IsTreeRoot(architect, issue.Tree) {
		return true, nil
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return record.OwnsUnder(members, issue.Tree, architect, issue), nil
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
	if issue.Status != fact.Status {
		if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: rejected stale hand-over event", "issue", issue.Key, "tree", handover.Tree, "linger", handover.Generation)
	return true, nil
}

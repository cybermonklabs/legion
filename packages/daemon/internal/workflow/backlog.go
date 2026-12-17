package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move to backlog of an issue whose run started pauses it (R36): it keeps its generation, plan,
// tasks, steps and claims. Its work is saved to origin first (record.IssueWorkspaceCheck.Save),
// through a live role's shim, while its agents still run, since a shim lives only as long as its
// agent. Once the save succeeds (backlogSaved) its claims stop with their sessions kept, its pod
// goes and its slot returns (record.SlotRule.KeepsSlot). A save that fails keeps the pod and the
// slot, records why (record.BacklogPause.SaveFailure), tells the owner once (backlogSaveFailed) and
// runs again at the outbox's retry. A todo before the save succeeds ends the pause, which stopped
// nothing, and starts each claim of the issue the daemon's own rule suspended (returnFromBacklog);
// a todo after it puts the issue in the waiting line (record.LineReturnedFromBacklog),
// whose promotion starts each claim on its session where it stopped (ResumeFromBacklog, admit's
// returnFromBacklog). A root's pause stops its own agents alone: its children keep their statuses.

// backlogLeave is the part of a leave of issue for status that a backlog's pause owns, and says
// whether the leave ends there. A backlog of an issue whose run started pauses it
// (pausesOnBacklog). A backlog of an issue whose pause already stopped its agents and saved its
// work, which a todo brought back to wait for its slot, keeps that pause as it stood: nothing runs
// to save. So does a backlog of an issue whose pause still saves: Dispatch's event of the backlog
// the first boot of this release wrote for a stop the release before made (BacklogStoppedTasks)
// finds that pause, which the boot made before Dispatch showed the backlog. Any other move of a
// paused issue out of the workflow ends its pause and leaves as for any issue, so a later todo
// enters it as a run of its own rather than as the pause's return.
func (e *Engine) backlogLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, status, by string) (bool, error) {
	if status == record.BacklogStatus {
		if issue.StoppedForBacklog() {
			e.logOnCommit(ctx, "workflow: a backlog keeps the saved pause of the issue that waited for its slot", "issue", issue.Key)
			return true, nil
		}
		if issue.SavingForBacklog() {
			e.logOnCommit(ctx, "workflow: a backlog keeps the pause of the issue whose save it waits for", "issue", issue.Key)
			return true, nil
		}
		pauses, err := e.pausesOnBacklog(ctx, tx, *issue)
		if err != nil {
			return true, err
		}
		if pauses {
			return true, e.pauseForBacklog(ctx, tx, *issue, by)
		}
	}
	if issue.Backlog == nil {
		return false, nil
	}
	if err := e.store.EndBacklogPause(ctx, tx, issue.Key); err != nil {
		return true, err
	}
	issue.Backlog = nil
	return false, nil
}

// pausesOnBacklog says whether a move to backlog pauses issue rather than taking it out of the
// workflow: it is in the workflow, its run has started — it holds its admission slot or has stood
// in a phase of its run (record.Issue.TakenBack) — and, for a root, the operator holds no tree
// under its key (record.OperatorHoldsTree), whose claims and pod are the operator's. An issue that
// never started has no agent and no work to save, and the line's return of a pause resumes claims:
// it opens no tree and starts no first phase.
func (e *Engine) pausesOnBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if !record.InWorkflow(issue) {
		return false, nil
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
			return false, err
		}
	}
	if issue.TakenBack {
		return true, nil
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue.Key }), nil
}

func (e *Engine) pauseForBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, by string) error {
	e.logOnCommit(ctx, "workflow: a move to backlog pauses the issue; its work is saved before its agents stop",
		"issue", issue.Key, "generation", issue.Generation, "by", by)
	if err := e.store.PauseForBacklog(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		return fmt.Errorf("pause %s for backlog: tree root %s is not recorded", issue.Key, issue.Tree)
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueWorkspaceCheck{Tree: issue.Tree, Generation: issue.Generation,
		TreeGeneration: root.TreeRun(), Save: true}); err != nil {
		return err
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s is backlog: %s paused it. Its work is saved to origin and its agents stop; a todo brings it back where it stands", issue.Key, by)})
}

// backlogSaved is the save of a pause made: the pause records it, every claim of the issue stops
// with its session kept, and the issue's pod goes once its close finds nothing unsaved
// (backlogReleased). A fact of a pause that is gone, already saved or of another generation
// changes nothing.
func (e *Engine) backlogSaved(ctx context.Context, tx pgx.Tx, fact intake.BacklogSaved) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !issue.SavingForBacklog() || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	if err := e.store.BacklogSaved(ctx, tx, issue.Key, issue.Generation, fact.Heads, e.now()); err != nil {
		return intake.Result{}, err
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if root == nil {
		return intake.Result{}, fmt.Errorf("stop %s for its backlog: tree root %s is not recorded", issue.Key, issue.Tree)
	}
	e.logOnCommit(ctx, "workflow: the backlog save of the issue is made; its agents stop and its pod goes",
		"issue", issue.Key, "generation", issue.Generation, "pushed", len(fact.Heads))
	if err := e.everyClaim(ctx, tx, *issue, "suspend", fmt.Sprintf("%s is backlog", issue.Key)); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation,
		TreeGeneration: root.TreeRun()})
}

// backlogSaveFailed records why a pause's work is not safe — its save failed, or its pod holds
// work made after the save — and tells the issue's owner at the first failure: the pod stays, and
// so does the slot (record.Issue.PauseHoldsSlot).
func (e *Engine) backlogSaveFailed(ctx context.Context, tx pgx.Tx, fact intake.BacklogSaveFailed) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Backlog == nil || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	first, err := e.store.BacklogSaveFailed(ctx, tx, issue.Key, fact.Failure)
	if err != nil || !first {
		return intake.Result{}, err
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.BacklogSaveFailedNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s is backlog, and its work is not safe on origin: %s. Its pod stays, and the daemon tries again. "+
			"Push the work it names, or ask a person to move %s to todo", issue.Key, fact.Failure, issue.Key)})
}

// backlogReleased is the close of a paused issue's pod, made once it found nothing unsaved: the
// pause's work is safe, so it gives its slot back, which the admission pass this fact owes frees
// for the line (record.SlotRule.KeepsSlot). A fact of a pause that is gone or of another
// generation changes nothing.
func (e *Engine) backlogReleased(ctx context.Context, tx pgx.Tx, fact intake.BacklogReleased) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !issue.StoppedForBacklog() || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the pod of the paused issue is gone with nothing unsaved; its slot comes back",
		"issue", issue.Key, "generation", issue.Generation)
	return intake.Result{}, e.store.BacklogReleased(ctx, tx, issue.Key, e.now())
}

// returnFromBacklog is a todo on a paused issue. A pause whose save has not succeeded ends here,
// and each claim of the issue that the daemon's own rule holds suspended starts again where it
// stands (startSuspendedOwners, as the boot starts it): the step a release before stopped, whose
// issue the first boot moved to backlog (BacklogStoppedTasks), stands so while its save fails. A
// saved pause stands in the line (record.Waiting), whose promotion resumes it at once on the slot
// it still holds, or on the slot admission gives it.
//
// Admission records the todo's status only after the engine applies it (admit/handlers.go, admit's
// recordObservation), so the record still holds the backlog Dispatch showed for the pause, which
// is out of the workflow. The owners are read with the issue as the todo leaves it: at todo, with
// its pause ended.
func (e *Engine) returnFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !issue.SavingForBacklog() {
		e.logOnCommit(ctx, "workflow: a todo brings the paused issue back into the line", "issue", issue.Key, "holds_slot", issue.PauseHoldsSlot())
		return nil
	}
	e.logOnCommit(ctx, "workflow: a todo ends the pause of the issue before its save", "issue", issue.Key)
	if err := e.store.EndBacklogPause(ctx, tx, issue.Key); err != nil {
		return err
	}
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for i := range issues {
		if issues[i].Key == issue.Key {
			issues[i].Status = "todo"
		}
	}
	owners, err := e.suspendedPhaseOwnersOf(ctx, tx, issues)
	if err != nil {
		return err
	}
	owners.suspended = slices.DeleteFunc(owners.suspended, func(owner suspendedOwner) bool {
		return owner.scope.issue.Key != issue.Key
	})
	return e.startSuspendedOwners(ctx, tx, owners, "todo")
}

// ResumeFromBacklog is the promotion of a paused issue a todo brought back: the pause ends, and
// the issue takes the status of where it stands again. The caller starts its claims.
func (e *Engine) ResumeFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, error) {
	if err := e.store.EndBacklogPause(ctx, tx, issue.Key); err != nil {
		return issue, err
	}
	status, observed := cmp.Or(PhaseStatus(record.StandsAt(issue)), "in_progress"), issue.Status
	issue.Backlog, issue.Status = nil, status
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return issue, err
	}
	e.logOnCommit(ctx, "workflow: the paused issue takes a slot again; its claims resume where they stopped",
		"issue", issue.Key, "generation", issue.Generation, "status", status)
	return issue, e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(status, observed, ""))
}

// backlogRefused is the notice that sets back a session's backlog on an issue: only a person or the
// project controller pauses work.
func backlogRefused(issue record.Issue, session string) record.Notice {
	return record.Notice{Kind: "status-reasserted", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("session %s set %s to backlog, and the daemon set it back to %s: only a person or the project controller pauses work by moving an issue to backlog, so ask one of them",
			session, issue.Key, issue.Status)}
}

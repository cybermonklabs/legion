<<<<<<< A
=======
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
<<<<<<< A
// tasks, steps and claims. The move is a person saying stop now: every running turn of the issue
// is cut off at once (supervise.RequestEnd.CutsTurn), every claim's session ends with its session
// kept, its pod goes, and its slot comes back at once, since the issue is out of the workflow
// (record.SlotRule.KeepsSlot). Nothing is saved: every turn's end pushes, so what the cut turn had
// not pushed is the most a pause loses. A todo puts the issue in the waiting line
// (record.LineReturnedFromBacklog), whose promotion starts each claim on its session where it
// stopped (ResumeFromBacklog, admit's returnFromBacklog). A pause stops every issue below it too
// (PauseBelowStop), each of which keeps its status and comes back with it.
// Taking the legion label off a root is the same move, and putting it back the same todo
// (labelMove): a paused root whose label is off comes back only once the label is back on it.

// backlogLeave is the part of a leave of issue for status that a backlog's pause owns, and says
// whether the leave ends there. A backlog of an issue whose run started pauses it
// (pausesOnBacklog). A backlog of an issue a pause already holds keeps that pause as it stood: one
// a todo brought back to wait for its slot has nothing of it running; one the first boot of this
// release made for a stop the release before made (BacklogStoppedTasks) is Dispatch's event of the
// backlog that boot wrote, which finds the pause the boot made before Dispatch showed the backlog;
// and the pause of a root whose legion label came off is the backlog's own. Any other move of a
// paused issue out of the workflow ends its pause and leaves as for any issue, so a later todo
// enters it as a run of its own rather than as the pause's return.
func (e *Engine) backlogLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, status, by string) (bool, error) {
	if status == record.BacklogStatus {
		if issue.Backlog != nil {
			e.logOnCommit(ctx, "workflow: a backlog keeps the pause that holds the issue", "issue", issue.Key)
=======
// tasks, steps and claims. Its work is saved to origin first (record.IssueWorkspaceCheck.Save),
// through a live role's shim, while its agents still run, since a shim lives only as long as its
// agent. Once the save succeeds (backlogSaved) its claims stop with their sessions kept, its pod
// goes and its slot returns (record.SlotRule.KeepsSlot). A save that fails keeps the pod and the
// slot, records why (record.BacklogPause.SaveFailure), tells the owner once (backlogSaveFailed) and
// runs again at the outbox's retry. A todo before the save succeeds ends the pause, since nothing
// stopped; a todo after it puts the issue in the waiting line (record.LineReturnedFromBacklog),
// whose promotion starts each claim on its session where it stopped (ResumeFromBacklog, admit's
// returnFromBacklog). A root's pause stops its own agents alone: its children keep their statuses.

// backlogLeave is the part of a leave of issue for status that a backlog's pause owns, and says
// whether the leave ends there. A backlog of an issue whose run started pauses it
// (pausesOnBacklog). A backlog of an issue whose pause already stopped its agents and saved its
// work, which a todo brought back to wait for its slot, keeps that pause as it stood: nothing runs
// to save. Any other move of a paused issue out of the workflow ends its pause and leaves as for
// any issue, so a later todo enters it as a run of its own rather than as the pause's return.
func (e *Engine) backlogLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, status, by string) (bool, error) {
	if status == record.BacklogStatus {
		if issue.StoppedForBacklog() {
			e.logOnCommit(ctx, "workflow: a backlog keeps the saved pause of the issue that waited for its slot", "issue", issue.Key)
>>>>>>> A-target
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
<<<<<<< A
// workflow: it is in the workflow, its run has started — it holds its admission slot, has stood
// in a phase of its run (record.Issue.TakenBack), or gave its slot back for a wait while its run
// goes on (record.Issue.ReleasedForWaitAt) — and, for a root, the operator holds no tree under
// its key (record.OperatorHoldsTree), whose claims and pod are the operator's. An issue that never
// started has no agent to stop, and the line's return of a pause resumes claims: it opens no tree
// and starts no first phase.
=======
// workflow: it is in the workflow, its run has started — it holds its admission slot or has stood
// in a phase of its run (record.Issue.TakenBack) — and, for a root, the operator holds no tree
// under its key (record.OperatorHoldsTree), whose claims and pod are the operator's. An issue that
// never started has no agent and no work to save, and the line's return of a pause resumes claims:
// it opens no tree and starts no first phase.
>>>>>>> A-target
func (e *Engine) pausesOnBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if !record.InWorkflow(issue) {
		return false, nil
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
			return false, err
		}
	}
	if issue.TakenBack || issue.ReleasedForWaitAt != nil {
		return true, nil
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue.Key }), nil
}

<<<<<<< A
// pauseForBacklog is a move to backlog's pause of issue (stopPause), told to the architect of a
// child.
func (e *Engine) pauseForBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, by string) error {
	if err := e.stopPause(ctx, tx, issue, fmt.Sprintf("%s is backlog", issue.Key), by); err != nil {
		return err
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s is backlog: %s paused it. Its running turns are cut off and its agents stop; what they had not pushed is not saved. A todo brings it back where it stands", issue.Key, by)})
}

// stopPause is the pause every stop of an issue makes: its pause is recorded, the session of every
// claim of the issue ends for reason (the outbox's end cuts a running turn off, since the issue
// stands paused) and its pod closes. by names the stop in the log.
func (e *Engine) stopPause(ctx context.Context, tx pgx.Tx, issue record.Issue, reason, by string) error {
	e.logOnCommit(ctx, "workflow: the issue is paused; its turns are cut off, its sessions end and its slot comes back",
=======
func (e *Engine) pauseForBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, by string) error {
	e.logOnCommit(ctx, "workflow: a move to backlog pauses the issue; its work is saved before its agents stop",
>>>>>>> A-target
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
<<<<<<< A
	if err := e.everyClaim(ctx, tx, issue, "end_session", reason); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation,
		TreeGeneration: root.TreeRun()})
}

// PauseBelowStop pauses an issue whose run started below an issue that stops it
// (record.Issue.AncestorStopped): a move to backlog, icebox or triage, or the legion label taken
// off a root, stops every issue below it as well (design row 31 of INFRA-3570, rule 2 of
// INFRA-6532's tree model). The pause is the backlog's own (stopPause), and it writes the issue no
// status, so it keeps the status Dispatch shows; it comes back when the issue above is back in the
// workflow with its label (record.Issue.ReturnsFromBacklog). An issue a pause already
// holds, and one whose run never started, are left as they are: the waiting line offers neither a
// start while an ancestor holds it (record.Waiting). It reports whether it paused issue. Admission's
// pass asks it of every issue it reads (admit's pauseBelowStops).
func (e *Engine) PauseBelowStop(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if !issue.AncestorStopped || issue.Backlog != nil {
		return false, nil
=======
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueWorkspaceCheck{Tree: issue.Tree, Generation: issue.Generation,
		TreeGeneration: root.TreeRun(), Save: true}); err != nil {
		return err
>>>>>>> A-target
	}
	pauses, err := e.pausesOnBacklog(ctx, tx, issue)
	if err != nil || !pauses {
		return false, err
	}
<<<<<<< A
	reason, _ := PauseWords(issue)
	return true, e.stopPause(ctx, tx, issue, reason, "an issue above it")
}

// returnFromBacklog is a todo on a paused issue, or the legion label put back on a paused root
// (labelMove); handed is whether the event shows the label. A root whose label is off stays
// paused, since only the label hands it back (record.Issue.ReturnsFromBacklog). Any other paused
// issue stands in the line (record.Waiting), whose promotion resumes it on the slot admission
// gives it.
func (e *Engine) returnFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, handed bool) error {
	if claim.IsTreeRoot(issue.Key, issue.Tree) && !handed {
		e.logOnCommit(ctx, "workflow: the paused root has no legion label; its pause stands until the label is back", "issue", issue.Key)
		return nil
	}
	e.logOnCommit(ctx, "workflow: the paused issue comes back into the line", "issue", issue.Key)
	return nil
=======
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
	if err := e.everyClaim(ctx, tx, *issue, "end_session", fmt.Sprintf("%s is backlog", issue.Key)); err != nil {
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

// returnFromBacklog is a todo on a paused issue. A pause whose save has not succeeded ends here:
// nothing of the issue stopped. A saved pause stands in the line (record.Waiting), whose
// promotion resumes it at once on the slot it still holds, or on the slot admission gives it.
func (e *Engine) returnFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !issue.SavingForBacklog() {
		e.logOnCommit(ctx, "workflow: a todo brings the paused issue back into the line", "issue", issue.Key, "holds_slot", issue.PauseHoldsSlot())
		return nil
	}
	e.logOnCommit(ctx, "workflow: a todo ends the pause of the issue before its save; nothing of it stopped", "issue", issue.Key)
	return e.store.EndBacklogPause(ctx, tx, issue.Key)
>>>>>>> A-target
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
>>>>>>> A-target

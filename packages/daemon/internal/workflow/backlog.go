package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move to backlog of an issue whose run started pauses it (R36): it keeps its generation, plan,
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
// workflow: it is in the workflow, its run has started — it holds its admission slot, has stood
// in a phase of its run (record.Issue.TakenBack), or gave its slot back for a wait while its run
// goes on (record.Issue.ReleasedForWaitAt) — and, for a root, the operator holds no tree under
// its key (record.OperatorHoldsTree), whose claims and pod are the operator's. An issue that never
// started has no agent to stop, and the line's return of a pause resumes claims: it opens no tree
// and starts no first phase.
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
// stands paused) and its pod closes. by names the stop in the log. Each end names the pause it was
// written for (record.SuperviseRequest.BacklogPause), so one that runs only after the pause has
// ended stops nothing: the return that ended it may have left the claim at work. The moment is
// kept to the microsecond, as the store keeps it, so it reads back as the issue's pause records it.
func (e *Engine) stopPause(ctx context.Context, tx pgx.Tx, issue record.Issue, reason, by string) error {
	e.logOnCommit(ctx, "workflow: the issue is paused; its turns are cut off, its sessions end and its slot comes back",
		"issue", issue.Key, "generation", issue.Generation, "by", by)
	at := e.now().UTC().Truncate(time.Microsecond)
	if err := e.store.PauseForBacklog(ctx, tx, issue.Key, at); err != nil {
		return err
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		return fmt.Errorf("pause %s for backlog: tree root %s is not recorded", issue.Key, issue.Tree)
	}
	if err := e.everyClaimOfPause(ctx, tx, issue, "end_session", reason, &at); err != nil {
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
	}
	pauses, err := e.pausesOnBacklog(ctx, tx, issue)
	if err != nil || !pauses {
		return false, err
	}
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

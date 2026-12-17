package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"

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
// stopped (ResumeFromBacklog, admit's returnFromBacklog). A root's pause stops its own agents
// alone: its children keep their statuses.

// backlogLeave is the part of a leave of issue for status that a backlog's pause owns, and says
// whether the leave ends there. A backlog of an issue whose run started pauses it
// (pausesOnBacklog). A backlog of a paused issue a todo brought back to wait for its slot keeps
// that pause as it stood: nothing of it runs. Any other move of a paused issue out of the workflow
// ends its pause and leaves as for any issue, so a later todo enters it as a run of its own rather
// than as the pause's return.
func (e *Engine) backlogLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, status, by string) (bool, error) {
	if status == record.BacklogStatus {
		if issue.StoppedForBacklog() {
			e.logOnCommit(ctx, "workflow: a backlog keeps the pause of the issue that waited for its slot", "issue", issue.Key)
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
// never started has no agent to stop, and the line's return of a pause resumes claims: it opens
// no tree and starts no first phase.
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

// pauseForBacklog records the pause, ends the session of every claim of the issue (the outbox's
// end cuts a running turn off, since the issue stands paused) and closes its pod.
func (e *Engine) pauseForBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue, by string) error {
	e.logOnCommit(ctx, "workflow: a move to backlog pauses the issue; its turns are cut off, its sessions end and its slot comes back",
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
	if err := e.everyClaim(ctx, tx, issue, "end_session", fmt.Sprintf("%s is backlog", issue.Key)); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation,
		TreeGeneration: root.TreeRun()}); err != nil {
		return err
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s is backlog: %s paused it. Its running turns are cut off and its agents stop; what they had not pushed is not saved. A todo brings it back where it stands", issue.Key, by)})
}

// returnFromBacklog is a todo on a paused issue: it stands in the line (record.Waiting), whose
// promotion resumes it on the slot admission gives it.
func (e *Engine) returnFromBacklog(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	e.logOnCommit(ctx, "workflow: a todo brings the paused issue back into the line", "issue", issue.Key)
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

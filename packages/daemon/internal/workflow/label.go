package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LabelMoves says whether fact takes the legion label off issue or puts it back on, with a status
// that keeps issue in the workflow: the label is what hands a root to Legion
// (record.Issue.HandedOver), so its move is a move of the root's work, which labelMove makes. A
// child runs under its tree with no label, so its label moves nothing, and a move out of the
// workflow is the leave's to decide, whatever the label does. The boot listing asks it too, so a
// label moved while the daemon was down reaches the engine as its event would (admit's
// applyListed).
func LabelMoves(issue record.Issue, fact intake.DispatchIssue) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) && issue.HandedOver != fact.HandedOver && !record.OutOfWorkflow(fact.Status)
}

// labelMove takes the legion label off a root as a move to backlog (R36), and the label put back
// as a todo on the pause it made, and says whether the event ends there (LabelMoves). A root whose
// run started is paused as a backlog pauses it (pausesOnBacklog, pauseForBacklog): its work is
// saved, its agents stop and its slot comes back. issue is read again with its pause, and the event
// goes on to its status, which the pause keeps as Dispatch shows it (putStanding). A root a pause
// already holds keeps it, and a root whose run never started waits in the line no longer
// (record.HeldLabelOff). A root that waits on a person is no root at work: its label's removal
// takes it out of the workflow, since Legion resumes no work another owner took (Unresumable). The
// label put back on a paused root is a todo on it (returnFromBacklog), and on a root no pause holds
// it is the observation admission records.
func (e *Engine) labelMove(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !LabelMoves(*issue, fact) {
		return false, nil
	}
	switch {
	case fact.HandedOver:
		if issue.Backlog == nil {
			return false, nil
		}
		return true, e.returnFromBacklog(ctx, tx, *issue, true)
	case issue.Backlog != nil:
		e.logOnCommit(ctx, "workflow: the legion label is off the paused root; its pause stands", "issue", issue.Key)
		return true, nil
	case issue.AwaitingPerson():
		return false, nil
	}
	pauses, err := e.pausesOnBacklog(ctx, tx, *issue)
	if err != nil || !pauses {
		return false, err
	}
	if err := e.pauseForBacklog(ctx, tx, *issue, movedBy(fact)); err != nil {
		return false, err
	}
	paused, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || paused == nil {
		return true, err
	}
	*issue = *paused
	return false, nil
}

// PauseWords is why issue's pause holds it and what a person does to bring it back, for the words
// a person or an agent reads: its move to backlog, its legion label taken off a root
// (record.Issue.LabelOff), both, or the pause of an issue above it (record.Issue.AncestorStopped).
func PauseWords(issue record.Issue) (why, back string) {
	backlog := issue.Status == record.BacklogStatus
	switch {
	case issue.LabelOff() && backlog:
		return issue.Key + " is backlog and has no legion label", "move " + issue.Key + " to todo and put the legion label back on it"
	case issue.LabelOff():
		return issue.Key + " has no legion label", "put the legion label back on " + issue.Key
	case backlog:
		return issue.Key + " is backlog", "move " + issue.Key + " to todo"
	case issue.AncestorStopped:
		return "an issue above " + issue.Key + " is paused", "bring back the issue above " + issue.Key + " (a todo, or its legion label put back)"
	}
	return issue.Key + " is backlog", "move " + issue.Key + " to todo"
}

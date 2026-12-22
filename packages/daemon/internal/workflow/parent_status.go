package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func judgesIssueClose(issue record.Issue) bool {
	return issue.Phase == phase.Verifying || isReopenedParentClose(issue, nil)
}

// isReopenedParentClose detects a Dispatch repair still waiting to close.
// Pass the stored wait if already decoded. A stale repair mark alone does not qualify.
func isReopenedParentClose(issue record.Issue, stored *record.StoredWait) bool {
	if issue.Phase != phase.Done || issue.Status != "in_progress" || issue.DispatchStatus != "in_progress" {
		return false
	}
	if stored != nil {
		return stored.ReopenedParent
	}
	wait, err := storedWaitOf(issue)
	return err == nil && wait.ReopenedParent
}

func parentStatusDecision(issue record.Issue, at phase.Phase, graphKnown, descendantsOpen, checksPass bool) coreworkflow.ParentStatusDecision {
	ownTasksOpen := at != phase.Verifying && at != phase.Done
	return coreworkflow.DecideParentStatus(ownTasksOpen, graphKnown, descendantsOpen, checksPass,
		issue.Phase == phase.Done && issue.Status == record.DoneStatus)
}

func (e *Engine) storedVerifyingStatus(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	wait, err := storedWaitOf(issue)
	if err != nil {
		return "", err
	}
	walks, err := readWalks(ctx, e.store, tx, issue)
	if err != nil {
		return "", err
	}
	at, _ := derivedStanding(issue, walks)
	// Only the close judge can act on passing checks.
	if writesVerifyingStatus(parentStatusDecision(issue, at, wait.GraphKnown, len(wait.OpenChildren) != 0, false)) {
		return PhaseStatus(phase.Verifying), nil
	}
	return "", nil
}

func (e *Engine) verifyingSetBack(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	status, err := e.storedVerifyingStatus(ctx, tx, issue)
	if err != nil || status != "" {
		return status, err
	}
	return issue.Status, nil
}

func writesVerifyingStatus(decision coreworkflow.ParentStatusDecision) bool {
	return decision == coreworkflow.ParentStatusExecution || decision == coreworkflow.ParentStatusWaitForChecks
}

func (e *Engine) applyVerifyingStatus(ctx context.Context, tx pgx.Tx, issue *record.Issue, decision coreworkflow.ParentStatusDecision, reason string) error {
	if !writesVerifyingStatus(decision) {
		// A preceding status write can be queued or already on Dispatch with its echo still in
		// flight. Keep the status that write chose so later rows follow the same order.
		return nil
	}
	status := PhaseStatus(phase.Verifying)
	if err := e.status(ctx, tx, *issue, status, reason); err != nil {
		return err
	}
	issue.Status = status
	return nil
}

func (e *Engine) reopenParentClose(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	opened, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	opened.Status = fact.Status
	wait, err := enteredAt(opened, e.now())
	if err != nil {
		return err
	}
	wait.ReopenedParent = true
	wait.Closed, wait.ChildWaitSince, wait.Failed = nil, nil, nil
	if err := putStoredWait(&opened, wait); err != nil {
		return err
	}
	if err := e.WriteIssue(ctx, tx, opened); err != nil {
		return err
	}
	return e.askCloseRead(ctx, tx, opened)
}

// A repaired parent has no task or run to finish a second time.
func (e *Engine) closeReopenedParent(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) error {
	old, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	closed := e.now()
	wait := e.waitOf(issue, view, old, closed)
	wait.ReopenedParent, wait.Closed = false, &closed
	if err := putStoredWait(&issue, wait); err != nil {
		return err
	}
	if err := e.publishWait(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.status(ctx, tx, issue, record.DoneStatus, ""); err != nil {
		return err
	}
	issue.Status = record.DoneStatus
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	return e.carryStandingWaits(ctx, tx, issue)
}

func (e *Engine) storeReopenedParentWait(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) error {
	old, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	return e.writeWait(ctx, tx, issue, old, e.waitOf(issue, view, old, e.now()), false)
}

// Event ancestors come from Dispatch, and include issues outside Legion's recorded tree.
func (e *Engine) askDispatchAncestorsRead(ctx context.Context, tx pgx.Tx, ancestors []string) error {
	issues, err := e.store.IssuesByKey(ctx, tx, ancestors)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if !claim.KeyOfProject(e.cfg.Project, issue.Key) || !judgesIssueClose(issue) {
			continue
		}
		if err := e.askCloseRead(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func judgesIssueClose(issue record.Issue) bool {
	if issue.Phase == phase.Verifying {
		return true
	}
	if issue.Phase != phase.Done || issue.Status != "in_progress" || issue.DispatchStatus != "in_progress" {
		return false
	}
	wait, err := storedWaitOf(issue)
	return err == nil && wait.ReopenedParent
}

func (e *Engine) parentCloseDecision(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) (coreworkflow.ParentStatusDecision, error) {
	open := false
	if view.answer != nil && (len(view.answer.Children) != 0 || issue.Phase == phase.Done) {
		plan, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return coreworkflow.ParentStatusNoWrite, err
		}
		open = plan != nil && slices.ContainsFunc(plan.Tasks, func(task record.PlanTask) bool {
			return task.State != record.TaskDone && task.State != record.TaskLeft
		})
	}
	return coreworkflow.DecideParentStatus(open, view.facts.ReadCounts(), len(view.wait.OpenChildren) != 0,
		view.wait.Done(), issue.Status == record.DoneStatus), nil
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
	return e.WriteIssue(ctx, tx, issue)
}

func (e *Engine) storeReopenedParentWait(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) error {
	old, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	return e.writeWait(ctx, tx, issue, old, e.waitOf(issue, view, old, e.now()))
}

// Event ancestors come from Dispatch, and include issues outside Legion's recorded tree.
func (e *Engine) askDispatchAncestorsRead(ctx context.Context, tx pgx.Tx, ancestors []string) error {
	if len(ancestors) == 0 {
		return nil
	}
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

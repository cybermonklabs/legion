package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func earlyMerge(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, task string) (*record.PullRequest, error) {
	if issue.Phase == phase.Verifying || !InWorkflow(issue) {
		return nil, nil
	}
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	eligible := func(t record.PlanTask) bool {
		return (task == "" || task == t.Task) && t.State == record.TaskDone && t.Place.Kind == record.PlaceMerge
	}
	found := false
	for _, t := range stored.Tasks {
		if eligible(t) {
			found = true
			break
		}
	}
	if !found {
		return nil, nil
	}
	rows, err := store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var latest *record.PullRequest
	for i := range rows {
		row := &rows[i]
		if t, ok := stored.TaskOf(row.Task); ok && eligible(t) && record.IssueMerged(row) &&
			(latest == nil || row.MergedAt.After(latest.MergedAt)) {
			latest = row
		}
	}
	return latest, nil
}

func (e *Engine) hasEarlyMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (bool, error) {
	pr, err := earlyMerge(ctx, e.store, tx, issue, task)
	return pr != nil, err
}

// An early read can record a failure and tell the owner, but cannot close the issue or replace
// the running plan. The final merge judges the close from a fresh read at its own basis.
func (e *Engine) rememberEarlyCheckWait(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal) error {
	pr, err := earlyMerge(ctx, e.store, tx, issue, "")
	if err != nil || pr == nil {
		return err
	}
	snapshot := issue
	snapshot.Merge = e.mergeOf(issue, *pr)
	entering, err := enteredAt(snapshot, snapshot.Merge.MergedAt)
	if err != nil {
		return err
	}
	view, err := e.closeWaitFrom(ctx, tx, snapshot, entering)
	if err != nil {
		return err
	}
	if err := e.recordCheckReasons(ctx, tx, issue, view); err != nil {
		return err
	}
	return e.storeWait(ctx, tx, issue, view, withdrawn)
}

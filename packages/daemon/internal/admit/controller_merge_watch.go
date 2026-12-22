package admit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const stalledMergeAfter = 3 * time.Hour

type mergeTask struct {
	issue string
	task  string
}

// stalledMerges builds the existing tick's list from the daemon's record. The controller needs
// this list precisely when GitHub moved without a delivery, so these are candidates, not evidence.
// A task in merging waits on its own pull request, then, once that merge is recorded, on each open
// pull request its issue links that still holds the close.
func (a *Admission) stalledMerges(ctx context.Context, tx pgx.Tx, issues []record.Issue) ([]record.StalledMerge, error) {
	var keys []string
	active := make(map[mergeTask]*record.Issue)
	for i := range issues {
		issue := &issues[i]
		if issue.Phase == phase.Held {
			continue
		}
		hasMerger := false
		for _, step := range issue.Running {
			if step.Phase == phase.Merging && step.Role == claim.RoleMerger && !step.Held {
				active[mergeTask{issue: issue.Key, task: step.Task}] = issue
				hasMerger = true
			}
		}
		if hasMerger {
			keys = append(keys, issue.Key)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	runs, err := a.store.OpenRuns(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	cutoff := a.now().Add(-stalledMergeAfter)
	var overdue []record.Run
	for _, run := range runs {
		if run.Role != claim.RoleMerger || run.PullRequest == nil || run.StartedAt.IsZero() || run.StartedAt.After(cutoff) {
			continue
		}
		issue := active[mergeTask{issue: run.Ref.Issue(), task: run.Ref.Task().String()}]
		if issue == nil || run.Ref.Generation() != issue.Generation {
			continue
		}
		overdue = append(overdue, run)
	}
	// The tick runs inside the fact's shared transaction, so every overdue run's row is one read.
	own, err := record.RunPullRequestRows(ctx, tx, overdue)
	if err != nil {
		return nil, err
	}
	sameRepo := a.engine.RepositoryRenames().Same
	var linkedByIssue map[string][]*record.PullRequest
	var stalled []record.StalledMerge
	for _, run := range overdue {
		task := mergeTask{issue: run.Ref.Issue(), task: run.Ref.Task().String()}
		pr := own[run.Ref]
		if pr == nil || record.LeftBehind(active[task], pr, sameRepo) {
			continue
		}
		waits := []*record.PullRequest{pr}
		switch {
		case pr.State == record.PullRequestMerged && !pr.MergedIntoIssueBase:
			// More than one task can wait on the same issue's links after its own merge.
			var known bool
			waits, known = linkedByIssue[task.issue]
			if !known {
				if waits, err = a.engine.OpenLinkedHolds(ctx, tx, task.issue); err != nil {
					return nil, err
				}
				if linkedByIssue == nil {
					linkedByIssue = make(map[string][]*record.PullRequest)
				}
				linkedByIssue[task.issue] = waits
			}
		case pr.State != record.PullRequestOpen:
			continue
		}
		for _, waited := range waits {
			if !waited.HeadUpdatedAt.After(cutoff) {
				stalled = append(stalled, record.StalledMerge{Issue: task.issue, Task: task.task, Repo: waited.Repo, Number: waited.Number})
			}
		}
	}
	return stalled, nil
}

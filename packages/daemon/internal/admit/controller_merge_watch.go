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
	// OpenRuns sorts by issue, so each issue waiting on linked merges appears once in the batch.
	var linkedIssues []string
	for _, run := range overdue {
		task := mergeTask{issue: run.Ref.Issue(), task: run.Ref.Task().String()}
		pr := own[run.Ref]
		if pr == nil || record.LeftBehind(active[task], pr, sameRepo) {
			delete(own, run.Ref)
			continue
		}
		if pr.State == record.PullRequestMerged && !pr.MergedIntoIssueBase &&
			(len(linkedIssues) == 0 || linkedIssues[len(linkedIssues)-1] != task.issue) {
			linkedIssues = append(linkedIssues, task.issue)
		}
	}
	linked, err := a.engine.OpenLinkedHolds(ctx, tx, linkedIssues)
	if err != nil {
		return nil, err
	}
	var stalled []record.StalledMerge
	for _, run := range overdue {
		pr := own[run.Ref]
		if pr == nil {
			continue
		}
		issue, task := run.Ref.Issue(), run.Ref.Task().String()
		switch {
		case pr.State == record.PullRequestOpen:
			if !pr.HeadUpdatedAt.After(cutoff) {
				stalled = append(stalled, record.StalledMerge{Issue: issue, Task: task, Repo: pr.Repo, Number: pr.Number})
			}
		case pr.State == record.PullRequestMerged && !pr.MergedIntoIssueBase:
			for _, wait := range linked[issue] {
				if !wait.HeadUpdatedAt.After(cutoff) {
					stalled = append(stalled, record.StalledMerge{Issue: issue, Task: task, Repo: wait.Repo, Number: wait.Number})
				}
			}
		}
	}
	return stalled, nil
}

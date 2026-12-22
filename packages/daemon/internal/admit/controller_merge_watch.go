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
	sameRepo := a.engine.RepositoryRenames().Same
	var stalled []record.StalledMerge
	for _, run := range runs {
		if run.Role != claim.RoleMerger || run.PullRequest == nil || run.StartedAt.IsZero() || run.StartedAt.After(cutoff) {
			continue
		}
		task := mergeTask{issue: run.Ref.Issue(), task: run.Ref.Task().String()}
		issue := active[task]
		if issue == nil || run.Ref.Generation() != issue.Generation {
			continue
		}
		pr, err := a.store.PullRequestRowOfRun(ctx, tx, run.Ref)
		if err != nil {
			return nil, err
		}
		if pr == nil || pr.State != record.PullRequestOpen || pr.HeadUpdatedAt.After(cutoff) || record.LeftBehind(issue, pr, sameRepo) {
			continue
		}
		stalled = append(stalled, record.StalledMerge{Issue: task.issue, Task: task.task, Repo: pr.Repo, Number: pr.Number})
	}
	return stalled, nil
}

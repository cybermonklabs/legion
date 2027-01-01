package issues

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) readCloseMergeInclusions(ctx context.Context, issue string, expected int64) (map[workflowstore.MergeInclusion]bool, error) {
	client := s.Deps.ResultsGitHubForAPI()
	if client == nil {
		return nil, nil
	}
	pool := s.Deps.Store.Pool
	var workflow *workflowstore.TaskWorkflow
	if err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		workflow, err = workflowstore.ReadTaskWorkflow(ctx, tx, issue)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read merge inclusion owed by %s: %w", issue, err)
	}
	if !workflow.Open || workflow.Revision != expected {
		return nil, nil
	}
	sought := make(map[workflowstore.MergeInclusion]bool)
	answers := make(map[workflowstore.MergeInclusion]bool)
	for i := range workflow.Tasks {
		slot := &workflow.Tasks[i]
		attempt := workflow.TaskResultAttempt(slot)
		inclusion, _, known := workflow.ReportMergeInclusion(attempt)
		if slot.Cancelled || !inclusion.CanCompare() || known || sought[inclusion] {
			continue
		}
		sought[inclusion] = true
		included, err := askMergeInclusion(ctx, client, s.Deps.ConflictWorker, workflow.DeliveryPull(attempt).Repository, inclusion)
		if err != nil {
			slog.WarnContext(ctx, "dispatch: could not read a reported commit's inclusion in its merge",
				append([]any{"issue", issue, "repository", inclusion.Repository, "reported", inclusion.Reported, "merge", inclusion.Merge}, apirefusal.LogFields(err)...)...)
			continue
		}
		answers[inclusion] = included
	}
	return answers, nil
}

// askMergeInclusion answers whether inclusion's head holds its reported commit: from the merge
// window's Git store where it holds both (delivery.StoredHolds), with no GitHub request and no
// token, else with GitHub's compare.
func askMergeInclusion(ctx context.Context, client *githubapp.Client, worker *conflicts.Client, repository string, inclusion workflowstore.MergeInclusion) (bool, error) {
	if included, known := delivery.StoredHolds(ctx, worker, repository, inclusion.Reported, inclusion.Head); known {
		return included, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return false, err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	return client.CommitOnBranch(ctx, token, owner, repo, inclusion.Head, inclusion.Reported)
}

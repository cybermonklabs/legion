package api

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) refreshCloseDelivery(ctx context.Context, issue string, expected int64) error {
	client := s.deps.resultsGitHub()
	if client == nil {
		return nil
	}
	pool := s.deps.Store.Pool
	var workflow *workflowstore.TaskWorkflow
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		workflow, err = workflowstore.ReadTaskWorkflow(ctx, tx, issue)
		return err
	}); err != nil {
		return fmt.Errorf("read merge inclusion owed by %s: %w", issue, err)
	}
	if !workflow.Open || workflow.Revision != expected {
		return nil
	}
	sought := make(map[workflowstore.MergeInclusion]bool)
	for i := range workflow.Tasks {
		slot := &workflow.Tasks[i]
		inclusion, _, known := workflow.ReportMergeInclusion(workflow.TaskResultAttempt(slot))
		if slot.Cancelled || inclusion.Merge == "" || known || sought[inclusion] {
			continue
		}
		sought[inclusion] = true
		included, err := askMergeInclusion(ctx, client, inclusion)
		if err != nil {
			slog.WarnContext(ctx, "dispatch: could not read a reported commit's inclusion in its merge",
				"issue", issue, "repository", inclusion.Repository, "reported", inclusion.Reported, "merge", inclusion.Merge, "error", githubapp.ShownErr(err))
			continue
		}
		if err := inclusion.Record(ctx, pool, included); err != nil {
			return fmt.Errorf("record whether %s is in the protected merge %s: %w", inclusion.Reported, inclusion.Merge, err)
		}
	}
	return nil
}

func askMergeInclusion(ctx context.Context, client *githubapp.Client, inclusion workflowstore.MergeInclusion) (bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(inclusion.Repository)
	if err != nil {
		return false, err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	return client.CommitOnBranch(ctx, token, owner, repo, inclusion.Merge, inclusion.Reported)
}

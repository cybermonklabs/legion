package api

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) readCloseMergeInclusions(ctx context.Context, issue string, expected int64) (map[workflowstore.MergeInclusion]bool, error) {
	client := s.Deps.ResultsGitHubForAPI()
	if client == nil {
		return nil, nil
	}
	pool := s.Deps.Store.Pool
	var workflow *workflowstore.TaskWorkflow
	inTransaction := pool.InSnapshot
	if core.AdmittedIssueWriteProject(ctx) != "" {
		inTransaction = func(ctx context.Context, read func(pgx.Tx) error) error {
			return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, read)
		}
	}
	if err := inTransaction(ctx, func(tx pgx.Tx) error {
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
		included, err := askMergeInclusion(ctx, client, workflow.DeliveryPull(attempt).Repository, inclusion)
		if err != nil {
			slog.WarnContext(ctx, "dispatch: could not read a reported commit's inclusion in its merge",
				"issue", issue, "repository", inclusion.Repository, "reported", inclusion.Reported, "merge", inclusion.Merge, "error", githubapp.ShownErr(err))
			continue
		}
		answers[inclusion] = included
	}
	return answers, nil
}

func askMergeInclusion(ctx context.Context, client *githubapp.Client, repository string, inclusion workflowstore.MergeInclusion) (bool, error) {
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

package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueBlockerEvidence struct {
	Plan         *model.PlanRecord  `json:"plan"`
	PullRequests []issueBlockerPull `json:"pull_requests"`
}

type issueBlockerPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Task   string `json:"task,omitempty"`
}

func (s *server) readIssueBlockerEvidence(ctx context.Context, key string) (*issueBlockerEvidence, error) {
	pool := s.deps.Store.Pool
	plan, err := workflowstore.NewestPlan(ctx, pool, key)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `select repo, number from pull_request_heads where issue_key = $1 order by repo, number`, key)
	if err != nil {
		return nil, err
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueBlockerPull, error) {
		var pull issueBlockerPull
		err := row.Scan(&pull.Repo, &pull.Number)
		return pull, err
	})
	if err != nil {
		return nil, err
	}
	answer := &issueBlockerEvidence{PullRequests: pulls}
	if plan == nil {
		return answer, nil
	}
	selected := planRecord(*plan)
	answer.Plan = &selected
	steps, err := workflowstore.IssueSteps(ctx, pool, key)
	if err != nil {
		return nil, err
	}
	for _, step := range steps {
		if step.Generation == plan.Generation && step.Kind == workflowstore.StepKindMerge && step.StartedAt != nil && step.PullRequest != nil {
			answer.PullRequests = append(answer.PullRequests, issueBlockerPull{Repo: step.PullRequest.Repo, Number: step.PullRequest.Number, Task: step.Task})
		}
	}
	return answer, nil
}

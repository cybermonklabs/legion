package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func (s *server) projectDeliveryRows(ctx context.Context, pop *deliveryPopulation) error {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return nil
	}
	var issues, sessions []string
	for _, rows := range [][]delivery.DeliveryPullRequest{pop.prs, pop.waiting} {
		for _, row := range rows {
			if row.IssueKey != nil {
				issues = append(issues, *row.IssueKey)
			}
			sessions = append(sessions, row.Sessions...)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, issues)
	if err != nil {
		return err
	}
	visibleSessions, err := s.projectVisibleSessions(ctx, sessions, viewer)
	if err != nil {
		return err
	}
	project := func(rows []delivery.DeliveryPullRequest) []delivery.DeliveryPullRequest {
		rows = slices.DeleteFunc(rows, func(row delivery.DeliveryPullRequest) bool {
			return row.IssueKey != nil && hidden[*row.IssueKey]
		})
		for i := range rows {
			if len(rows[i].Sessions) > 0 && !visibleSessions[rows[i].Sessions[0]] {
				if pop.hiddenParent == nil {
					pop.hiddenParent = make(map[delivery.PullRequestKey]bool)
				}
				pop.hiddenParent[delivery.PullRequestKey{Repo: rows[i].Repo, Number: rows[i].Number}] = true
			}
			if slices.ContainsFunc(rows[i].Sessions, func(id string) bool { return !visibleSessions[id] }) {
				rows[i].Sessions = slices.DeleteFunc(slices.Clone(rows[i].Sessions), func(id string) bool { return !visibleSessions[id] })
			}
		}
		return rows
	}
	pop.prs, pop.waiting = project(pop.prs), project(pop.waiting)
	return nil
}

func (s *server) projectDeliveryCheckRuns(ctx context.Context, repo string, checks delivery.RunsWithJobs) (delivery.RunsWithJobs, error) {
	if !viewerHidesRows(ctx) {
		return checks, nil
	}
	var numbers []int32
	for _, run := range checks.Runs {
		if run.PRNumber != nil {
			numbers = append(numbers, int32(*run.PRNumber))
		}
	}
	if len(numbers) == 0 {
		return checks, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select number, issue_key from pull_request_heads
		where lower(repo) = lower($1) and number = any($2::int[]) and issue_key is not null`, repo, numbers)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	defer rows.Close()
	type attribution struct {
		number int
		issue  string
	}
	var attributions []attribution
	var keys []string
	for rows.Next() {
		var linked attribution
		if err := rows.Scan(&linked.number, &linked.issue); err != nil {
			return delivery.RunsWithJobs{}, err
		}
		attributions = append(attributions, linked)
		keys = append(keys, linked.issue)
	}
	if err := rows.Err(); err != nil {
		return delivery.RunsWithJobs{}, err
	}
	rows.Close()
	hidden, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, keys)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	if len(hidden) == 0 {
		return checks, nil
	}
	hiddenNumbers := make(map[int]bool, len(hidden))
	for _, linked := range attributions {
		if hidden[linked.issue] {
			hiddenNumbers[linked.number] = true
		}
	}
	checks.Runs, checks.Jobs = runsWhere(checks.Runs, checks.Jobs, func(run delivery.DeliveryRun) bool {
		return run.PRNumber == nil || !hiddenNumbers[*run.PRNumber]
	})
	return checks, nil
}

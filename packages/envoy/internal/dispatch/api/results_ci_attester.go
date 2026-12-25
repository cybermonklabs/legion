package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const reviewerHasTester = "The task's assigned tester records this check when its CI job does not run."

type ciReviewerPlan struct {
	plan *workflowstore.Plan
	runs []workflowstore.StepRead
}

func annotateCIReviewers(ctx context.Context, q queryer, results map[string][]displaymodel.CheckResult) error {
	var plans map[string]ciReviewerPlan
	for _, group := range results {
		for i := range group {
			result := &group[i]
			if !result.CIAbsent || result.Role != "reviewer" {
				continue
			}
			basis, read := plans[result.IssueKey]
			if !read {
				var err error
				basis.plan, err = workflowstore.NewestPlan(ctx, q, result.IssueKey)
				if err != nil {
					return err
				}
				if basis.plan != nil {
					basis.runs, err = workflowstore.IssueSteps(ctx, q, result.IssueKey)
					if err != nil {
						return err
					}
				}
				if plans == nil {
					plans = make(map[string]ciReviewerPlan)
				}
				plans[result.IssueKey] = basis
			}
			var assigned bool
			if task := basis.taskOf(*result); task != nil {
				assigned = basis.hasTester(task)
			} else {
				var seq *int64
				if result.IssueKey == result.CheckIssueKey {
					seq = result.EventSeq
				}
				if err := q.QueryRow(ctx, `
					select exists (
						select 1 from jsonb_array_elements(coalesce((
							select payload->'holders' from events
							where issue_key = $1 and type = 'issue.role_holders_changed'
								and case when $3::bigint is null then created_at <= $2 else seq < $3 end
							order by seq desc limit 1
						), '[]'::jsonb)) as holder
						where holder->>'role' = 'tester'
					)`, result.IssueKey, result.CreatedAt, seq).Scan(&assigned); err != nil {
					return fmt.Errorf("read the testing assignment of result %s: %w", result.ID, err)
				}
			}
			if assigned {
				result.NotCounted = reviewerHasTester
			}
		}
	}
	return nil
}

func (b ciReviewerPlan) taskOf(result displaymodel.CheckResult) *workflowstore.PlanTask {
	if b.plan == nil {
		return nil
	}
	if len(b.plan.Tasks) == 1 {
		return &b.plan.Tasks[0]
	}
	for i := len(b.runs) - 1; i >= 0; i-- {
		run := &b.runs[i]
		if run.Generation != b.plan.Generation || run.Kind != workflowstore.StepKindStep || run.Session != result.Session || run.Role != result.Role ||
			run.StartedAt == nil || run.StartedAt.After(result.CreatedAt) ||
			(run.PullRequest != nil && result.CommitRepo != nil && !strings.EqualFold(run.PullRequest.Repo, *result.CommitRepo)) {
			continue
		}
		return b.task(run.Task)
	}
	return nil
}

func (b ciReviewerPlan) task(id string) *workflowstore.PlanTask {
	for i := range b.plan.Tasks {
		if task := &b.plan.Tasks[i]; task.ID == id {
			return task
		}
	}
	return nil
}

func (b ciReviewerPlan) hasTester(task *workflowstore.PlanTask) bool {
	if b.testsAt(task, 0) {
		return true
	}
	if task.Attesters != nil {
		for _, attester := range *task.Attesters {
			if also := b.task(attester.Task); also != nil && b.testsAt(also, attester.Place) {
				return true
			}
		}
	}
	return false
}

func (b ciReviewerPlan) testsAt(task *workflowstore.PlanTask, at int) bool {
	place := 0
	for _, word := range task.Steps {
		for _, step := range workflowstore.JoinedSteps(word) {
			place++
			if at != 0 && place != at {
				continue
			}
			role, _, _ := strings.Cut(step, ":")
			if role == "tester" {
				return true
			}
			for i := range b.runs {
				run := &b.runs[i]
				if run.Generation == b.plan.Generation && run.Kind == workflowstore.StepKindStep &&
					run.Task == task.ID && run.Place == place && run.Role == role && run.Type == "testing" {
					return true
				}
			}
		}
	}
	return false
}

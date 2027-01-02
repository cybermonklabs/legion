package issues

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type timelineTaskSigns struct {
	LargePullRequest  *core.LargePullSign `json:"large_pull_request"`
	SlowFirstRunHours *float64            `json:"slow_first_run_hours"`
	SentBack          *int                `json:"sent_back" required:"true" description:"Number of failed tests or reviews that sent this task back. A native check counts against its recorded failure targets. A positional check counts against its own task. A separate check task keeps the run on its own row. Null means the count was not read, as on a child task."`
}

type timelineOwnTaskSigns struct {
	tasks []core.TaskForSigns
	facts core.TaskSignFacts
}

func (answer *issueTimeline) readTaskSignFacts(ctx context.Context, q store.Queryer, failures map[string][]string) error {
	tasks := answer.taskSignRequests(failures)
	facts, err := core.ReadIssueTaskSignFacts(ctx, q, answer.IssueKey, tasks)
	if err != nil {
		return err
	}
	for i := range tasks {
		answer.Tasks[i].SentBack = new(facts.SentBack(i))
	}
	answer.taskSigns = timelineOwnTaskSigns{tasks: tasks, facts: facts}
	return nil
}

func (answer *issueTimeline) finishTaskSigns(ctx context.Context, tx pgx.Tx, deadline time.Time, project string, viewer model.Viewer, preceding *error) {
	if len(answer.taskSigns.tasks) == 0 {
		return
	}
	if *preceding != nil {
		answer.SignsIncomplete = true
		return
	}
	var signs []core.TaskSigns
	complete, err := answer.readOptionalTimeline(ctx, tx, deadline, func(q store.Queryer) error {
		var readErr error
		signs, readErr = core.ReadIssueTaskSignModels(ctx, q, viewer, project, answer.AsOf, answer.taskSigns.tasks, answer.taskSigns.facts)
		return readErr
	})
	answer.SignsIncomplete = answer.SignsIncomplete || !complete
	*preceding = err
	if complete {
		answer.applyTaskSignModels(signs)
	}
}

func (answer *issueTimeline) taskSignRequests(failures map[string][]string) []core.TaskForSigns {
	var requests []core.TaskForSigns
	for _, task := range answer.Tasks {
		if task.IssueKey != "" {
			break
		}
		var request core.TaskForSigns
		for _, run := range task.Runs {
			if run.Retrospective {
				continue
			}
			fact := core.TaskSignRun{
				ID: run.id, Role: run.Role, StartedAt: run.StartedAt, EndedAt: run.EndedAt, FailedTargets: failures[run.id],
			}
			if run.Result != nil {
				fact.Result = *run.Result
			}
			request.Runs = append(request.Runs, fact)
		}
		for _, output := range task.Outputs {
			if pull := output.timelinePullRequest; pull != nil {
				request.Pulls = append(request.Pulls, delivery.PullRequestKey{Repo: pull.Repo, Number: pull.Number})
			}
		}
		requests = append(requests, request)
	}
	return requests
}

func (answer *issueTimeline) applyTaskSignModels(signs []core.TaskSigns) {
	for i, sign := range signs {
		answer.Tasks[i].SlowFirstRunHours = sign.SlowFirstRunHours
		if len(sign.LargePulls) != 0 {
			largest := slices.MaxFunc(sign.LargePulls, func(a, b core.LargePullSign) int { return cmp.Compare(a.Ratio, b.Ratio) })
			answer.Tasks[i].LargePullRequest = &largest
		}
	}
}

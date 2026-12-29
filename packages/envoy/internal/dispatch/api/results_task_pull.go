package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// taskAgentPullRepository names the repository of a hidden pull request that heads, or headed, each of commits and
// belongs to a task of issue that the agent was launched for. The daemon gives the agent that pull request to test, so
// a result it records there has to be taken, or a link of a hidden issue could keep the check from ever passing.
//
// It is empty for everybody else, and their refusal has to stay that of an unknown commit. So the credential has to
// prove the agent's session, and a daemon's credential the role it holds, whatever the project's proven_sessions says:
// a call that only names a session gets nothing here. The repository is all that leaves, since the stored result has to
// name it where it is not the issue's own.
func (s *server) taskAgentPullRepository(ctx context.Context, q store.Queryer, issue string, agent model.Actor, commits ...string) (string, error) {
	if !agent.Proven || sessionOf(agent) == "" || len(commits) == 0 {
		return "", nil
	}
	launched, err := launchedAttempts(ctx, q, issue, agent.ID)
	if err != nil || len(launched) == 0 {
		return "", err
	}
	reader, _ := viewerFrom(ctx)
	cut, workflow, err := s.workflowPullCut(ctx, q, reader, func() (*workflowstore.TaskWorkflow, error) {
		return workflowstore.ReadTaskWorkflowAs(ctx, q, store.OwnerReadsTaskWorkflow, issue)
	})
	if err != nil || cut.Empty() {
		return "", err
	}
	works := make(map[string]bool)
	for _, id := range launched {
		attempt := workflow.Attempt(id)
		if attempt == nil || !workflow.TeamHoldsAttempt(attempt) || !hasBoundTaskSession(attempt, 0) || attempt.LatestLaunch().Session != agent.ID {
			continue
		}
		if works[id], err = taskTeamWorks(ctx, q, issue, attempt); err != nil {
			return "", err
		}
	}
	var repositories []string
	var numbers []int
	for _, pull := range cut.TaskPulls(workflow.TaskWorkflow, func(attempt *report.TaskAttempt) bool { return attempt != nil && works[attempt.ID] }) {
		if cut.Hidden(pull.Repository, pull.Number) {
			repositories, numbers = append(repositories, pull.Repository), append(numbers, pull.Number)
		}
	}
	if len(numbers) == 0 {
		return "", nil
	}
	var repository string
	err = q.QueryRow(ctx, `
		select coalesce(h.read_via, h.repo)
		from unnest($1::text[], $2::integer[]) pull(repo, number)
		join pull_request_heads h on lower(h.repo) = pull.repo and h.number = pull.number
		where not exists (
			select from unnest($3::text[]) asked(sha)
			where asked.sha <> h.head_sha and not exists (
				select from pull_request_former_heads f
				where lower(f.repo) = lower(h.repo) and f.number = h.number and f.head_sha = asked.sha))
		order by h.repo, h.number limit 1`, repositories, numbers, commits).Scan(&repository)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the pull requests of the tasks of %s that a commit heads: %w", issue, err)
	}
	return repository, nil
}

// launchedAttempts lists the attempts of the issue's tasks that session was launched for by a team on whose issue it
// holds a role now. Another issue's team can hold a task, and its agent's role is on that issue.
func launchedAttempts(ctx context.Context, q store.Queryer, issue, session string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct a.id::text
		from workflow_run_launches l
		join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
		join issue_role_session_holders h on h.issue_key = coalesce(nullif(a.task->>'team_issue', ''), a.issue_key)
			and h.session = l.session and h.daemon_proven
		where l.issue_key = $1 and l.session = $2 and not l.retired`, issue, session)
	if err != nil {
		return nil, fmt.Errorf("read the tasks of %s that a session was launched for: %w", issue, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

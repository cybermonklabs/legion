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
// belongs to a task of issue that the agent works on. The issue's daemon gives the agent that pull request to test, so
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
	own, err := holdsProvenRole(ctx, q, issue, agent)
	if err != nil {
		return "", err
	}
	if !own {
		var launched bool
		if err := q.QueryRow(ctx, `select exists (select from workflow_run_launches
			where issue_key = $1 and session = $2 and not retired)`, issue, agent.ID).Scan(&launched); err != nil || !launched {
			return "", err
		}
	}
	reader, _ := viewerFrom(ctx)
	cut, workflow, err := s.workflowPullCut(ctx, q, reader, func() (*workflowstore.TaskWorkflow, error) {
		return workflowstore.ReadTaskWorkflow(ctx, q, issue)
	})
	if err != nil || cut.Empty() {
		return "", err
	}
	holds := func(*report.TaskAttempt) bool { return true }
	if !own {
		if holds, err = launchedAttempts(ctx, q, workflow, agent); err != nil {
			return "", err
		}
	}
	if workflow.Plan == nil && own {
		cut = cut.ForOwnDaemon()
	}
	var repositories []string
	var numbers []int
	for _, pull := range cut.TaskPulls(workflow.TaskWorkflow, holds) {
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

// launchedAttempts admits the attempts that another issue's team holds now and launched the agent for. Such an agent
// holds its role on the team's issue.
func launchedAttempts(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, agent model.Actor) (func(*report.TaskAttempt) bool, error) {
	works := make(map[string]bool)
	for i := range workflow.Attempts {
		attempt := &workflow.Attempts[i]
		if attempt.TeamIssue == "" || attempt.TeamIssue == workflow.Issue || !workflow.TeamHoldsAttempt(attempt) ||
			!hasBoundTaskSession(attempt, 0) || attempt.LatestLaunch().Session != agent.ID {
			continue
		}
		held, err := holdsProvenRole(ctx, q, attempt.TeamIssue, agent)
		if held && err == nil {
			works[attempt.ID], err = taskTeamWorks(ctx, q, workflow.Issue, attempt)
		}
		if err != nil {
			return nil, err
		}
	}
	return func(attempt *report.TaskAttempt) bool { return attempt != nil && works[attempt.ID] }, nil
}

func holdsProvenRole(ctx context.Context, q store.Queryer, issue string, agent model.Actor) (bool, error) {
	held, err := readIssueActorRole(ctx, q, issue, agent)
	return held.role != "" && held.daemonProven, err
}

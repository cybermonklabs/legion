package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TaskWaitLaunches(ctx context.Context, pool *Pool, token claim.Token, generation uint64, session string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, pool, `where l.claim_token = $1 and l.process_generation = $2 and l.session = $3
		and l.ended_at is null`, token, generation, session)
}

func TaskWaitLaunch(ctx context.Context, pool *Pool, issue, task, attempt string, number uint64) (SavedTaskLaunch, bool, error) {
	launches, err := taskLaunchList(ctx, pool, `where l.issue = $1 and l.task_key = $2 and l.attempt::text = $3
		and l.launch = $4`, issue, task, attempt, number)
	if err != nil || len(launches) == 0 {
		return SavedTaskLaunch{}, false, err
	}
	return launches[0], true, nil
}

func TaskWaitLaunchEnded(ctx context.Context, pool *Pool, saved SavedTaskLaunch) (bool, error) {
	return ReadOnly(ctx, pool, "read whether the launch of a task wait ended", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var ended bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches l join claims c on c.token = l.claim_token
			where l.issue = $1 and l.task_key = $2 and l.attempt = $3::uuid and l.launch = $4
			  and (l.ended_at is not null or l.process_generation > 0 and l.process_generation = c.process_ended_generation
			       and c.process_ended_at is not null and l.process_locator->>'incarnation' = c.process_ended_incarnation))`,
			saved.Issue, saved.Task, saved.Attempt, saved.Launch).Scan(&ended)
		return ended, err
	})
}

func (l SavedTaskLaunch) TaskWaitProof() report.TaskWaitProof {
	return report.TaskWaitProof{Task: l.Task, Attempt: l.Attempt, Launch: l.Launch, Session: l.Session,
		TeamRun: l.TeamRun, BindingID: l.BindingID}
}

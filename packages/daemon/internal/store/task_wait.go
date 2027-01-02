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

// TaskWaitLaunchesOf reads the launches of issue that recorded a session and a claim: the launches whose task may declare a
// wait.
func TaskWaitLaunchesOf(ctx context.Context, pool *Pool, issue string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, pool, `where l.issue = $1 and l.session <> '' and l.claim_token <> ''
		order by l.task_key, l.attempt, l.launch`, issue)
}

func (l SavedTaskLaunch) TaskWaitProof() report.TaskWaitProof {
	return report.TaskWaitProof{Task: l.Task, Attempt: l.Attempt, Launch: l.Launch, Session: l.Session,
		TeamRun: l.TeamRun, BindingID: l.BindingID}
}

// TaskProcessEnded says whether the process that ran the launch is gone. The claim says it first: the launch gets its own end
// only when the task is launched again, and a standing wait holds that back. A stop takes the process and its end from the
// claim, so a claim without a process has ended the one that the launch had.
func TaskProcessEnded(ctx context.Context, pool *Pool, launch SavedTaskLaunch) (bool, error) {
	if launch.EndedAt != nil {
		return true, nil
	}
	return ReadOnly(ctx, pool, "read whether the process of a task launch ended", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var ended bool
		err := tx.QueryRow(ctx, `select exists (select 1 from task_agent_launches l join claims c on c.token = l.claim_token
			where l.issue = $1 and l.task_key = $2 and l.attempt::text = $3 and l.launch = $4 and l.process_generation > 0
			and (c.generation > l.process_generation or c.locator is null and l.process_locator is not null
				or c.process_ended_at is not null
				and c.process_ended_generation = l.process_generation
				and c.process_ended_incarnation = l.process_locator->>'incarnation'))`,
			launch.Issue, launch.Task, launch.Attempt, launch.Launch).Scan(&ended)
		return ended, err
	})
}

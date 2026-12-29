package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *Store) TaskRetryIssues(ctx context.Context, token claim.Token) ([]string, error) {
	return ReadOnly(ctx, s.pool, "read the task issues a worker's launches still stand under", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct l.issue from task_agent_launches l
			join task_issue_custody t on t.team_run = l.team_run
			where l.claim_token = $1 order by l.issue`, string(token))
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func (s *Store) EndStoppedTaskLaunch(ctx context.Context, token claim.Token, launch claim.TaskLaunch, proof claim.TaskLaunchProof,
	stop int64, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l
			set ended_at = coalesce(l.ended_at, c.process_ended_at, now())
			from claims c
			where c.token = l.claim_token and c.token = $1 and c.locator is null and c.state = any($8)
			  and c.stopped_start_row = $9 and c.generation = $10
			  and c.stopped_start_row <> 0 and c.last_start_row <= greatest(c.stopped_start_row, 0)
			  and l.issue = $2 and l.task_key = $3 and l.attempt = $4::uuid and l.launch = $5
			  and l.team_run = $6::uuid and l.binding_id = $7::uuid
			  and l.process_generation <= c.generation`,
			string(token), launch.Issue, launch.Task, launch.Attempt, launch.Launch, proof.TeamRun, proof.BindingID,
			claimStateNames(supervise.RunsNothingStates()), stop, int64(generation))
		if err != nil {
			return fmt.Errorf("end the launch %d of %s that the stop of %s ended: %w", launch.Launch, launch.Issue, token, err)
		}
		if ended := tag.RowsAffected(); ended != 1 {
			return fmt.Errorf("end the launch %d of %s that the stop of %s ended: the store ended %d launches of binding %s under the stop mark %d at generation %d, which the retry read: %w",
				launch.Launch, launch.Issue, token, ended, proof.BindingID, stop, generation, ErrTaskCustodyChanged)
		}
		return nil
	})
}

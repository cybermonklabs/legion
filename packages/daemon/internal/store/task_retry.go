package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	stop int64, stopped bool, generation uint64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches l
			set ended_at = coalesce(l.ended_at, c.process_ended_at, now())
			from claims c
			where c.token = l.claim_token and c.token = $1 and c.state = any($8)
			  and (c.locator is null or c.process_ended_at is not null and c.process_ended_generation = c.generation
			       and c.locator->>'incarnation' = c.process_ended_incarnation)
			  and c.stopped_start_row = $9 and c.generation = $10
			  and (c.stopped_start_row <> 0 and c.last_start_row <= greatest(c.stopped_start_row, 0)) = $11::boolean
			  and l.issue = $2 and l.task_key = $3 and l.attempt = $4::uuid and l.launch = $5
			  and l.team_run = $6::uuid and l.binding_id = $7::uuid
			  and l.process_generation <= c.generation`,
			string(token), launch.Issue, launch.Task, launch.Attempt, launch.Launch, proof.TeamRun, proof.BindingID,
			claimStateNames(supervise.RunsNothingStates()), stop, int64(generation), stopped)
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

func StartTaskRetryPastStop(ctx context.Context, pool *Pool, token claim.Token, mark int64) (int64, error) {
	var row int64
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var stored int64
		if err := tx.QueryRow(ctx, `select stopped_start_row from claims where token = $1 for update`, string(token)).Scan(&stored); err != nil {
			return fmt.Errorf("read the stop mark of %s that its retry starts past: %w", token, err)
		}
		if stored != mark {
			return fmt.Errorf("the store holds the stop mark %d of %s, not the mark %d its retry read: %w", stored, token, mark, supervise.ErrStopMoved)
		}
		if err := tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('outbox', 'id')::regclass)`).Scan(&row); err != nil {
			return fmt.Errorf("take the outbox row the retry of %s starts at past its stop mark %d: %w", token, mark, err)
		}
		if _, err := tx.Exec(ctx, `update claims set last_start_row = greatest(last_start_row, $2) where token = $1`, string(token), row); err != nil {
			return fmt.Errorf("start %s at outbox row %d past its stop mark %d: %w", token, row, mark, err)
		}
		return nil
	})
	return row, err
}

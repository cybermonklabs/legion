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

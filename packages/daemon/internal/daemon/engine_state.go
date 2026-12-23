package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func readEngineAttemptState(ctx context.Context, tx pgx.Tx, project string) ([]api.EngineAttemptView, error) {
	rows, err := tx.Query(ctx, `select a.attempt_id::text, coalesce(a.request_id::text, ''), a.issue_key,
  a.role, a.session_id, a.state from session_attempts a
  join engine_issues i on i.issue_key = a.issue_key and i.project = $1 and i.mode = 'a2'
  and i.run_epoch = a.run_epoch and i.mode_epoch = a.mode_epoch
  order by a.issue_key, a.intent_at, a.attempt_id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[api.EngineAttemptView])
}

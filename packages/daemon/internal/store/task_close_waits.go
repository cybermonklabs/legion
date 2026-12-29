package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

func (s *Store) PutTaskCloseWait(ctx context.Context, project, issue string, revision int64, heads []report.TaskCloseWaitHead) error {
	if heads == nil {
		heads = []report.TaskCloseWaitHead{}
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The pull request can change while Dispatch's issue revision stays the same.
		_, err := tx.Exec(ctx, `insert into task_close_waits as held (project, issue, revision, in_flight)
			values ($1, $2, $3, $4) on conflict (project, issue) do update
			set revision = excluded.revision, in_flight = excluded.in_flight
			where held.revision <= excluded.revision
			and (held.revision, held.in_flight) is distinct from (excluded.revision, excluded.in_flight)`,
			project, issue, revision, heads)
		return err
	})
}

func ReadTaskCloseWaits(ctx context.Context, tx pgx.Tx, project string, issues []string) (map[string][]report.TaskCloseWaitHead, error) {
	rows, err := tx.Query(ctx, `select issue, in_flight from task_close_waits
		where project = $1 and issue = any($2::text[]) and in_flight <> '[]'::jsonb`, project, issues)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	waits := make(map[string][]report.TaskCloseWaitHead)
	for rows.Next() {
		var issue string
		var heads []report.TaskCloseWaitHead
		if err := rows.Scan(&issue, &heads); err != nil {
			return nil, err
		}
		waits[issue] = heads
	}
	return waits, rows.Err()
}

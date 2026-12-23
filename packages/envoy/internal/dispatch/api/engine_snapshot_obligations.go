package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func readEngineSnapshotObligations(ctx context.Context, tx pgx.Tx, result *engineevent.EngineSnapshot) error {
	rows, err := tx.Query(ctx, `
		select o.obligation_id::text, o.addressed_issue,
		       to_char(o.owed_since at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
		       to_char(o.deadline at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		from work_obligations o join issues i on i.key = o.addressed_issue
		where i.project_key = $1 and o.state = 'open' order by o.owed_since, o.obligation_id`, result.Project)
	if err != nil {
		return err
	}
	result.Obligations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineSnapshotObligation])
	return err
}

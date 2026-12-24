package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func readEngineSnapshotIssues(ctx context.Context, tx pgx.Tx, result *engineevent.EngineSnapshot) error {
	rows, err := tx.Query(ctx, `
		select i.key, i.status, i.last_seq, i.run_epoch, i.mode, i.mode_epoch, 'active',
		       exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`),
		       coalesce(e.eligible,false), coalesce(e.eligibility_revision,0),
		       coalesce(b.holds and b.work_record_revision = w.record_revision, false), coalesce(b.basis_revision, 0),
		       null::text, null::text,
		       to_char(i.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		from issues i left join issue_close_basis b on b.issue_key = i.key
		left join work_records w on w.issue_key = i.key
		left join issue_eligibility e on e.issue_key = i.key
		where i.project_key = $1 order by i.key`, result.Project)
	if err != nil {
		return err
	}
	result.Issues, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineSnapshotIssue])
	return err
}

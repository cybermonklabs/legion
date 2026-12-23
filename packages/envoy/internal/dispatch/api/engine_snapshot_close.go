package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func readEngineSnapshotIssues(ctx context.Context, tx pgx.Tx, result *engineevent.EngineSnapshot) error {
	rows, err := tx.Query(ctx, `
		select i.key, i.status, i.last_seq, i.run_epoch, i.mode, i.mode_epoch, i.mode_state,
		       coalesce('legion' = any(i.labels), false),
		       coalesce((eligibility.engine_payload->'payload'->>'eligible')::boolean, false),
		       coalesce((eligibility.engine_payload->'payload'->>'eligibility_revision')::bigint, 0),
		       coalesce(b.holds and b.work_record_revision = w.record_revision, false), coalesce(b.basis_revision, 0),
		       case when goal.type='issue.goal_opened' then goal.engine_payload->'payload'->>'goal_id' end,
		       case when goal.type='issue.goal_opened' then goal.engine_payload->'payload'->>'opened_at' end,
		       to_char(i.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		from issues i left join issue_close_basis b on b.issue_key = i.key
		left join work_records w on w.issue_key = i.key
		left join lateral (
		    select e.engine_payload from events e
		    where e.issue_key=i.key and e.type='issue.eligibility_changed' and `+servingSnapshotFact+`
		    order by e.seq desc limit 1
		) eligibility on true
		left join lateral (
		    select e.type,e.engine_payload from events e
		    where e.issue_key=i.key and e.type in ('issue.goal_opened','issue.goal_closed') and `+servingSnapshotFact+`
		    order by e.seq desc limit 1
		) goal on true
		where i.project_key = $1 order by i.key`, result.Project)
	if err != nil {
		return err
	}
	result.Issues, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineSnapshotIssue])
	return err
}

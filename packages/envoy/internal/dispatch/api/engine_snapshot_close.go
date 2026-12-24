package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func readEngineSnapshotIssues(ctx context.Context, tx pgx.Tx, result *engineevent.EngineSnapshot) error {
	rows, err := tx.Query(ctx, `
		select i.key, i.status, i.last_seq, i.run_epoch, i.mode, i.mode_epoch, coalesce(ms.mode_state, 'active'),
		       (select marked.write_id::text
		        from events e join event_write_ids marked
		          on marked.issue_key = i.key and marked.write_id = (e.engine_payload->'payload'->>'request_id')::uuid
		        where i.mode = 'a1' and i.status = 'done'
		          and e.engine_project = i.project_key and e.engine_issue_key = i.key
		          and e.event_seq is not null and e.type = 'issue.status_changed'
		          and e.engine_payload->>'mode' = 'a1'
		          and e.engine_payload->>'run_epoch' = i.run_epoch::text
		          and e.engine_payload->'payload'->>'previous_run_epoch' = (i.run_epoch - 1)::text
		          and e.engine_payload->'payload'->>'new_status' = 'done'
		          and e.engine_payload->'payload'->>'writer_kind' = 'daemon'
		          and e.engine_payload->'payload'->>'reason' = 'close'
		        order by e.event_seq desc limit 1),
		       exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`),
		       false, 0::bigint,
		       coalesce(b.holds and b.work_record_revision = w.record_revision, false), coalesce(b.basis_revision, 0),
		       null::text, null::text,
		       to_char(i.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		from issues i left join issue_close_basis b on b.issue_key = i.key
		left join work_records w on w.issue_key = i.key
		left join issue_mode_states ms on ms.issue_key = i.key
		where i.project_key = $1 order by i.key`, result.Project)
	if err != nil {
		return err
	}
	result.Issues, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineSnapshotIssue])
	return err
}

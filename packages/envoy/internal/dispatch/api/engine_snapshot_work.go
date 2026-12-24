package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func readEngineSnapshotWork(ctx context.Context, tx pgx.Tx, result *engineevent.EngineSnapshot) error {
	rows, err := tx.Query(ctx, `
		select r.request_id::text, r.issue_key, r.role, r.runtime_handle, r.agent_key,
		       r.state, r.run_epoch, r.mode_epoch
		from work_session_requests r join issues i on i.key = r.issue_key
		where i.project_key = $1 and r.runtime_handle is not null
		  and r.run_epoch=i.run_epoch and r.mode_epoch=i.mode_epoch and r.state='wanted'
		order by r.issue_key, r.request_id`, result.Project)
	if err != nil {
		return err
	}
	result.SessionRequests, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (engineevent.EngineSnapshotSessionRequest, error) {
		var item engineevent.EngineSnapshotSessionRequest
		err := row.Scan(&item.RequestID, &item.IssueKey, &item.Role, &item.RuntimeHandle, &item.AgentKey,
			&item.State, &item.RunEpoch, &item.ModeEpoch)
		item.State = workRequestState(item.State, true)
		return item, err
	})
	if err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `select i.key, a.authority_epoch, a.session_attempt::text
		from issues i join issue_architect_authority a on a.issue_key = i.key and a.run_epoch = i.run_epoch
		where i.project_key = $1 order by i.key`, result.Project)
	if err != nil {
		return err
	}
	result.ArchitectAuthority, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineSnapshotAuthority])
	return err
}

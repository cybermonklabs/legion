package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func readEngineSnapshotWork(ctx context.Context, tx pgx.Tx, result *engineevent.EngineSnapshot) error {
	rows, err := tx.Query(ctx, `
		select r.request_id::text, r.issue_key, r.role, r.runtime_handle, r.agent_key,
		       r.state, r.run_epoch, r.mode_epoch, r.run_epoch = i.run_epoch and r.mode_epoch = i.mode_epoch
		from work_session_requests r join issues i on i.key = r.issue_key
		where i.project_key = $1 and r.runtime_handle is not null order by r.issue_key, r.request_id`, result.Project)
	if err != nil {
		return err
	}
	result.SessionRequests, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (engineevent.EngineSnapshotSessionRequest, error) {
		var item engineevent.EngineSnapshotSessionRequest
		var current bool
		err := row.Scan(&item.RequestID, &item.IssueKey, &item.Role, &item.RuntimeHandle, &item.AgentKey,
			&item.State, &item.RunEpoch, &item.ModeEpoch, &current)
		item.State = workRequestState(item.State, current)
		return item, err
	})
	if err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `select key, architect_authority_epoch, architect_session_attempt::text from issues
		where project_key = $1 and architect_session_attempt is not null order by key`, result.Project)
	if err != nil {
		return err
	}
	result.ArchitectAuthority, err = pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EngineSnapshotAuthority])
	return err
}

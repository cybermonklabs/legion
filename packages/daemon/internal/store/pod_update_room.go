package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type PodUpdateRoom struct {
	Since         time.Time
	ActiveFor     time.Duration
	Withdrawals   int
	ExpirySeen    bool
	RequestReason string
}

func (s *Store) PodUpdateRoomRequests(ctx context.Context, project string) (map[string][]string, error) {
	return ReadOnly(ctx, s.pool, "read the pod update requests of "+project, func(ctx context.Context, tx pgx.Tx) (map[string][]string, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `select issue, pod_uid from pod_update_room where project = $1 and requested`, project)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		requests := map[string][]string{}
		for rows.Next() {
			var issue, pod string
			if err := rows.Scan(&issue, &pod); err != nil {
				return nil, err
			}
			requests[issue] = append(requests[issue], pod)
		}
		return requests, rows.Err()
	})
}

func (s *Store) ReadPodUpdateRoom(ctx context.Context, project, issue, pod string, now time.Time) (PodUpdateRoom, error) {
	return ReadOnly(ctx, s.pool, "read the pod update room hold of "+issue, func(ctx context.Context, tx pgx.Tx) (PodUpdateRoom, error) {
		var room PodUpdateRoom
		var since *time.Time
		var pausedMicros int64
		err := tx.QueryRow(ctx, `select nullif(room.began_at, '-infinity'::timestamptz), room.withdrawals, room.expiry_seen, room.request_reason,
			coalesce((select (extract(epoch from sum(greatest(interval '0',
				least(coalesce(p.ended_at, $4::timestamptz), $4) - greatest(p.began_at, room.began_at)))) * 1000000)::bigint
				from project_pauses p where isfinite(room.began_at) and p.project = upper(room.project) and p.began_at < $4
				and (p.ended_at is null or p.ended_at > room.began_at)), 0)
			from pod_update_room room where room.project = $1 and room.issue = $2 and room.pod_uid = $3`,
			project, issue, pod, now).Scan(&since, &room.Withdrawals, &room.ExpirySeen, &room.RequestReason, &pausedMicros)
		if errors.Is(err, pgx.ErrNoRows) {
			return PodUpdateRoom{}, nil
		}
		if err != nil {
			return PodUpdateRoom{}, err
		}
		if since != nil {
			room.Since = *since
			room.ActiveFor = now.Sub(room.Since) - time.Duration(pausedMicros)*time.Microsecond
		}
		return room, nil
	})
}

func (s *Store) PodUpdateWithdrawn(ctx context.Context, project, issue, round string) (bool, error) {
	pod := supervise.PodOfRound(round)
	if pod == "" {
		return false, nil
	}
	return ReadOnly(ctx, s.pool, "read the pod update withdrawal of "+issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var withdrawals int
		err := tx.QueryRow(ctx, `select withdrawals from pod_update_room
			where project = $1 and issue = $2 and pod_uid = $3`, project, issue, pod).Scan(&withdrawals)
		if errors.Is(err, pgx.ErrNoRows) {
			withdrawals = 0
			err = nil
		}
		return round != supervise.PodRoundAfter(pod, withdrawals), err
	})
}

func (s *Store) StartPodUpdateRoom(ctx context.Context, project, issue, pod string, now time.Time) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into pod_update_room (project, issue, pod_uid, began_at) values ($1, $2, $3, $4)
			on conflict (project, issue, pod_uid) do update set began_at = excluded.began_at
			where not isfinite(pod_update_room.began_at)`, project, issue, pod, now)
		return err
	})
}

func (s *Store) WithdrawPodUpdateForRoom(ctx context.Context, project, issue, pod string, withdrawals int, requestReason string,
	enqueue func(context.Context, pgx.Tx) error) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update pod_update_room set withdrawals = withdrawals + 1, requested = $5 <> '', request_reason = $5
			where project = $1 and issue = $2 and pod_uid = $3 and withdrawals = $4`, project, issue, pod, withdrawals, requestReason)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return enqueue(ctx, tx)
	})
}

func (s *Store) KeepLegacyPodUpdateRequest(ctx context.Context, project, issue, pod, reason string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_update_room room set requested = true
			where room.project = $1 and room.issue = $2 and room.pod_uid = $3 and room.withdrawals > 0 and not room.requested
				and exists (select 1 from claims c where c.project = room.project and c.issue = room.issue and not c.over
					and c.update_round = $4 and c.update_reasons = $5 and c.update_opened_at is not null
					and c.update_round_epoch_opened_at is distinct from c.update_opened_at)`,
			project, issue, pod, supervise.PodRound(pod), reason)
		return err
	})
}

func (s *Store) ReportPodUpdateRequestWaitingForWorker(ctx context.Context, project, issue, pod string,
	enqueue func(context.Context, pgx.Tx) error) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
			select 'pod-update-request-waiting-for-worker', jsonb_build_array(project, issue, pod_uid, withdrawals)::text
			from pod_update_room where project = $1 and issue = $2 and pod_uid = $3 and requested
			on conflict do nothing`, project, issue, pod)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return enqueue(ctx, tx)
	})
}

func (s *Store) AdvancePodUpdateRoomEpoch(ctx context.Context, project, issue, pod string, epoch int, clearRequest bool) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into pod_update_room (project, issue, pod_uid, began_at, withdrawals)
			values ($1, $2, $3, '-infinity'::timestamptz, $4::integer + 1)
			on conflict (project, issue, pod_uid) do update set withdrawals = excluded.withdrawals,
				requested = not $5::boolean and pod_update_room.requested,
				request_reason = case when $5 then '' else pod_update_room.request_reason end
			where pod_update_room.withdrawals = $4`, project, issue, pod, epoch, clearRequest)
		return err
	})
}

func (s *Store) CancelPodUpdateRoomRequest(ctx context.Context, project, issue, pod, reason string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_update_room set requested = false, request_reason = ''
			where project = $1 and issue = $2 and pod_uid = $3 and request_reason = $4`, project, issue, pod, reason)
		return err
	})
}

func (s *Store) RecordPodUpdateRoomExpiry(ctx context.Context, project, issue, pod string) (bool, error) {
	var first bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update pod_update_room set expiry_seen = true
			where project = $1 and issue = $2 and pod_uid = $3 and not expiry_seen`, project, issue, pod)
		first = err == nil && tag.RowsAffected() == 1
		return err
	})
	return first, err
}

func (s *Store) ForgetPodUpdateRoom(ctx context.Context, project, issue, pod string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from pod_update_room where project = $1 and issue = $2 and pod_uid = $3`, project, issue, pod)
		return err
	})
}

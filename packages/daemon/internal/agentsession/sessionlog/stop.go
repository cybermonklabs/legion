package sessionlog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ModelAttempt reads the durable outcome of a model attempt without loading its raw provider data.
func (l *PG) ModelAttempt(ctx context.Context, sid uuid.UUID, turn int, attemptID string) (event.Event, error) {
	if turn <= 0 || attemptID == "" {
		return event.Event{}, ErrWriter
	}
	var result event.Event
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		events, _, err := queryEvents(ctx, tx, `kind in ('model_reply', 'model_charge')
			and body ->> 'turn' = $2 and body ->> 'attempt_id' = $3`, sid, fmt.Sprint(turn), attemptID)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return ErrNoAttempt
		}
		if len(events) != 1 {
			return fmt.Errorf("%w: duplicate model attempt", ErrHistory)
		}
		result = events[0]
		return nil
	})
	return result, err
}

// Activities reads each named session's activity and kept-input count in one query.
func (l *PG) Activities(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Activity, error) {
	result := make(map[uuid.UUID]Activity)
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		clear(result)
		rows, err := tx.Query(ctx, pg.Read(`select id, case
			when cardinality(stop_pending) > 0 then 'stopping'
			when cardinality(held_by) > 0 then 'held'
			when open_turn > 0 or cardinality(open_calls) > 0 then 'running'
			when stopped_seq is not null then 'stopped'
			else 'idle' end, kept_inputs
			from sessions where id = any($1::uuid[])`, ids))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			var activity Activity
			if err := rows.Scan(&id, &activity.Activity, &activity.Waiting); err != nil {
				return err
			}
			result[id] = activity
		}
		return rows.Err()
	})
	return result, err
}

func stopOutcome(ctx context.Context, tx pg.Tx, sid uuid.UUID, deliveryID string) (StopOutcome, error) {
	var out StopOutcome
	var completeSeq *int64
	var body []byte
	err := tx.QueryRow(ctx, pg.Read(`select requested.seq, completed.seq, completed.body
		from events requested left join lateral (
			select seq, body from events where session_id = requested.session_id and kind = 'stop_complete'
				and (body ->> 'request_seq')::bigint = requested.seq order by seq limit 1
		) completed on true
		where requested.session_id = $1 and requested.kind = 'stop_requested' and requested.delivery_id = $2`, sid, deliveryID)).
		Scan(&out.RequestSeq, &completeSeq, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return StopOutcome{}, ErrNoStop
	}
	if err != nil {
		return StopOutcome{}, err
	}
	if completeSeq != nil {
		var complete event.StopComplete
		if err := json.Unmarshal(body, &complete); err != nil {
			return StopOutcome{}, fmt.Errorf("%w: stop completion: %w", ErrHistory, err)
		}
		out.CompleteSeq = *completeSeq
		out.SettledInputSeqs = complete.SettledInputSeqs
		out.Migrated = complete.Migrated
	}
	return out, nil
}

// StopOutcome reads the request and its completion, if one has committed.
func (l *PG) StopOutcome(ctx context.Context, sid uuid.UUID, deliveryID string) (StopOutcome, error) {
	var outcome StopOutcome
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		var err error
		outcome, err = stopOutcome(ctx, tx, sid, deliveryID)
		return err
	})
	return outcome, err
}

// StopSettlement distinguishes a live completion from an imported completion, whose hold remains.
func (l *PG) StopSettlement(ctx context.Context, sid uuid.UUID, deliveryID string) (StopSettlement, error) {
	var result StopSettlement
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		result = StopSettlement{}
		outcome, err := stopOutcome(ctx, tx, sid, deliveryID)
		if err != nil {
			return err
		}
		result.Outcome = outcome
		result.Complete = outcome.CompleteSeq != 0
		result.Migrated = result.Complete && outcome.Migrated
		result.Settled = result.Complete && !result.Migrated
		if !result.Migrated {
			return nil
		}
		return tx.QueryRow(ctx, pg.Read(`select coalesce(array_agg(distinct executor order by executor), '{}'::text[])
			from legacy_holds h cross join lateral unnest(h.executor_ids) executor
			where h.session = $1 and h.delivery_id = $2 and h.complete_seq = $3`, sid, deliveryID, outcome.CompleteSeq)).Scan(&result.Held)
	})
	return result, err
}

// StopStatus reads the pending stop and its remaining work from one database snapshot.
func (l *PG) StopStatus(ctx context.Context, sid uuid.UUID) (StopStatus, error) {
	var status StopStatus
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		status = StopStatus{}
		head, err := readHead(ctx, tx, sid)
		if err != nil {
			return err
		}
		status.HeldBy, status.OpenTurn = head.HeldBy, head.OpenTurn
		rows, err := tx.Query(ctx, pg.Read(`select seq, at, body from events where session_id = $1
			and kind = 'stop_requested' and seq = any($2::bigint[]) order by seq`, sid, head.StopPending))
		if err != nil {
			return err
		}
		for rows.Next() {
			var pending PendingStop
			var body []byte
			if err := rows.Scan(&pending.Seq, &pending.Since, &body); err != nil {
				rows.Close()
				return err
			}
			var request event.StopRequested
			if err := json.Unmarshal(body, &request); err != nil {
				rows.Close()
				return fmt.Errorf("%w: stop request: %w", ErrHistory, err)
			}
			pending.DeliveryID = request.DeliveryID
			status.Pending = append(status.Pending, pending)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(status.Pending) != len(head.StopPending) {
			return fmt.Errorf("%w: pending stop has no request", ErrHistory)
		}
		rows, err = tx.Query(ctx, pg.Read(`select call.id, coalesce(started.body ->> 'executor_id', '')
			from unnest($2::text[]) with ordinality as call(id, position)
			left join lateral (select body from events where session_id = $1 and call_id = call.id
				and kind = 'tool_started' order by seq limit 1) started on true order by call.position`, sid, head.OpenCalls))
		if err != nil {
			return err
		}
		for rows.Next() {
			var call OpenCall
			if err := rows.Scan(&call.CallID, &call.ExecutorID); err != nil {
				rows.Close()
				return err
			}
			status.OpenCalls = append(status.OpenCalls, call)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if err := tx.QueryRow(ctx, pg.Read(`select array(select distinct (child.value ->> 'child')::uuid
			from events listed cross join lateral jsonb_array_elements(coalesce(listed.body -> 'children', '[]'::jsonb)) child(value)
			where listed.session_id = $1 and listed.kind = 'stop_children'
			and (listed.body ->> 'request_seq')::bigint = any($2::bigint[])
			and not exists (select 1 from events acknowledged where acknowledged.session_id = $1
				and acknowledged.kind = 'child_stopped' and acknowledged.body ->> 'child' = child.value ->> 'child'
				and acknowledged.body ->> 'child_request_seq' = child.value ->> 'child_request_seq') order by 1)`, sid, head.StopPending)).Scan(&status.Awaiting); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, pg.Read(`select array(select id from sessions where `+effectiveQuarantine+`
			and (id = $1 or $1 = any(held_by)) order by id)`, sid)).Scan(&status.Quarantined); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, pg.Read(`select array(select distinct stop.call_id from executor_stops stop
			join events started on started.session_id = stop.session_id and started.call_id = stop.call_id
			and started.kind = 'tool_started' where stop.session_id = $1 and started.body ->> 'namespace' = 'true'
			order by stop.call_id)`, sid)).Scan(&status.LegacyNamespaces); err != nil {
			return err
		}
		keys := make([]string, 0, len(head.Reapers))
		for key := range head.Reapers {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			state := head.Reapers[key]
			if state.Fenced || len(state.Lost) == 0 && state.LastStarted <= state.Cutoff && state.LastReserved <= state.SettledReserved {
				continue
			}
			id, incText, ok := strings.Cut(key, "/")
			// Executor IDs may contain '/'; the final component is always the incarnation.
			if at := strings.LastIndexByte(key, '/'); at >= 0 {
				id, incText, ok = key[:at], key[at+1:], true
			}
			inc, err := uuid.Parse(incText)
			if !ok || err != nil {
				return fmt.Errorf("%w: invalid reaper key %q", ErrHistory, key)
			}
			wait := EvidenceWait{Incarnation: event.Incarnation{ExecutorID: id, Incarnation: inc}}
			if err := tx.QueryRow(ctx, pg.Read(`select host_ref, evidence from executor_incarnations where executor_id = $1 and incarnation = $2`, id, inc)).Scan(&wait.HostRef, &wait.Evidence); err != nil {
				return fmt.Errorf("%w: missing executor incarnation %s: %w", ErrHistory, inc, err)
			}
			for _, generation := range state.Lost {
				status.AwaitingEvidence = append(status.AwaitingEvidence, EvidenceWait{Incarnation: wait.Incarnation, HostRef: wait.HostRef, Generation: generation, Lost: true, Evidence: wait.Evidence})
			}
			if (state.LastStarted > state.Cutoff || state.LastReserved > state.SettledReserved) && !slices.Contains(state.Lost, state.Generation) {
				wait.Generation = state.Generation
				status.AwaitingEvidence = append(status.AwaitingEvidence, wait)
			}
		}
		slices.SortFunc(status.AwaitingEvidence, func(a, b EvidenceWait) int {
			if c := cmp.Compare(a.ExecutorID, b.ExecutorID); c != 0 {
				return c
			}
			if c := strings.Compare(a.Incarnation.Incarnation.String(), b.Incarnation.Incarnation.String()); c != 0 {
				return c
			}
			return cmp.Compare(a.Generation, b.Generation)
		})
		return nil
	})
	return status, err
}

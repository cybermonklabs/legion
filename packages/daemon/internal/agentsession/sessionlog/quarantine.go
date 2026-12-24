package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Three observed failures on one history exhaust one build's retry budget.
// Failed I/O and unsupported event layouts never count.
const sessionFaultLimit = 3

// Inputs recorded by a gateway, parent or child are not driver progress.
const driverDecisions = `select 1 from events where session_id = sessions.id and author = 'driver'
	and kind not in ('input','close_requested','cancel_requested','compact_requested','workspace_set')`

func eligibleBuild(revision, limit string) string {
	return `(fault_head is null or coalesce((fault_builds -> ` + revision + `::text ->> 'count')::int, 0) < ` + limit +
		` or exists (` + driverDecisions + ` and seq > fault_head))`
}

func (l *PG) RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error {
	reason = strings.ToValidUTF8(strings.ReplaceAll(reason, "\x00", "�"), "�")
	if reason == "" {
		return errors.New("sessionlog: a session fault needs a reason")
	}
	const maxReasonBytes = 512
	if len(reason) > maxReasonBytes {
		n := maxReasonBytes
		for !utf8.RuneStart(reason[n]) {
			n--
		}
		reason = reason[:n]
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var count int
		var parent *uuid.UUID
		err := tx.QueryRow(ctx, pg.Write(`with locked as materialized (
				select head_seq, lease_epoch, lease_expires_at, quarantined, fault_epoch, fault_head, fault_seq, fault_builds,
					coalesce((select seq from events where session_id = sessions.id and author = 'driver'
						and kind not in ('input','close_requested','cancel_requested','compact_requested','workspace_set')
						order by seq desc limit 1), 0) as driver_head
				from sessions where id = $1 for no key update
			), at_point as materialized (
				select driver_head, case when fault_head = driver_head and fault_seq = $6 then fault_builds else '{}'::jsonb end as builds
				from locked where `+fence("$2", "clock_timestamp()")+` and driver_head <= $3 and head_seq >= $3 and $6 <= $3
					and not quarantined and fault_epoch is distinct from $2
			), observed as (
				select driver_head, builds, case when builds -> $5::text ->> 'reason' = $4::text
					then (builds -> $5::text ->> 'count')::int + 1 else 1 end as failures from at_point
			), fault as (
				update sessions set fault_epoch = $2, fault_head = observed.driver_head, fault_seq = $6, fault_reason = $4,
					fault_count = observed.failures, fault_builds = observed.builds ||
						jsonb_build_object($5::text, jsonb_build_object('count', observed.failures, 'reason', $4::text))
				from observed where id = $1 returning fault_count, parent_id
			)
			select fault_count, parent_id from fault`, sid, epoch, head, reason, l.revision, failedAt)).Scan(&count, &parent)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // A newer head or holder makes this observation stale.
		}
		if err != nil || count < sessionFaultLimit {
			return err
		}
		if _, err := tx.Exec(ctx, pg.Write(`update sessions set quarantined = true, quarantined_at = clock_timestamp(),
			unreadable_at = case when $2::boolean then $3::bigint end,
			lease_owner = null, lease_expires_at = clock_timestamp() where id = $1`, sid, unreadable, failedAt)); err != nil {
			return err
		}
		// The executor already drains durable stop requests independently of any
		// session driver. Do not parse the damaged replay or invent a tool result.
		if _, err := tx.Exec(ctx, pg.Write(`insert into executor_stops (executor_id, session_id, call_id, epoch)
			select e.body ->> 'executor_id', s.id, e.call_id, s.lease_epoch
			from sessions s join events e on e.session_id = s.id and e.call_id = any(s.open_calls)
			where s.id = $1 and e.kind = 'tool_started' and e.author = 'executor' and e.body ->> 'executor_id' <> ''
			on conflict (executor_id, session_id, call_id) do nothing`, sid)); err != nil {
			return err
		}
		if parent != nil {
			in, err := event.New(event.KindInput, event.AuthorDriver, event.Input{
				DeliveryID: fmt.Sprintf("child-quarantine:%s:%d", sid, epoch), Source: event.SourceChildQuarantined, Wake: true,
				Items: []event.Item{event.Text(event.RoleUser, fmt.Sprintf("The subagent %s was set aside, not ended: %s", sid, reason))},
			})
			if err != nil {
				return err
			}
			if _, _, err := appendEvents(ctx, tx, *parent, nil, gatewayDoor, event.SessionActor(sid), l.operators, AppendOpts{}, []event.Event{in}); err != nil && !errors.Is(err, ErrEnded) {
				return fmt.Errorf("notify parent %s of quarantine: %w", *parent, err)
			}
		}
		return notifySessionState(ctx, tx, sid)
	})
}

// Quarantine describes a session that is currently set aside.
type Quarantine struct {
	Session uuid.UUID
	Reason  string
	Since   *time.Time
	Builds  []string
}

// ListQuarantined does not acquire leases or read event bodies.
func (l *PG) ListQuarantined(ctx context.Context) ([]Quarantine, error) {
	var list []Quarantine
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		list = list[:0]
		rows, err := tx.Query(ctx, pg.Read(`select id, fault_reason, quarantined_at,
			array(select key from jsonb_each(fault_builds) where (value ->> 'count')::int >= $1 order by key)
			from sessions where quarantined order by id`, sessionFaultLimit))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var q Quarantine
			if err := rows.Scan(&q.Session, &q.Reason, &q.Since, &q.Builds); err != nil {
				return err
			}
			list = append(list, q)
		}
		return rows.Err()
	})
	return list, err
}

// ClearQuarantine uses the deployment's driver database role. It does not
// discard input, settle calls or rewrite history. A driver next reconciles
// tool records under a new lease, treating a missing start record as uncertain.
func (l *PG) ClearQuarantine(ctx context.Context, sid uuid.UUID, actor event.Actor) error {
	if !actor.CanAct() || actor.Kind != event.ActorPerson {
		return errors.New("sessionlog: a quarantine release must name a person")
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update sessions set quarantined = false, quarantined_at = null,
			fault_count = 0, fault_epoch = null, fault_head = null, fault_seq = null, fault_reason = null, fault_builds = '{}', unreadable_at = null
			where id = $1 and quarantined`, sid))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return missingOr(ctx, tx, sid, nil)
		}
		if _, err := tx.Exec(ctx, pg.Write(`insert into session_quarantine_releases (session_id, actor) values ($1, $2)`,
			sid, actor.String())); err != nil {
			return err
		}
		return notifySessionState(ctx, tx, sid)
	})
}

func notifySessionState(ctx context.Context, tx pg.Tx, sid uuid.UUID) error {
	body, err := json.Marshal(Notice{Session: sid, StateChanged: true})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, pg.Write(`select pg_notify($1, $2)`, Channel, string(body)))
	return err
}

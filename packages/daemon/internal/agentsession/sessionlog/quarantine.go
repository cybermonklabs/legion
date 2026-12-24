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
const sessionCrashLimit = 5

// Inputs recorded by a gateway, parent or child are not driver progress.
const driverDecisionRows = `from events where session_id = sessions.id and author = 'driver'
	and kind not in ('input','close_requested','cancel_requested','compact_requested','workspace_set')`
const driverHead = `coalesce((select seq ` + driverDecisionRows + ` order by seq desc limit 1), 0)`

func eligibleBuild(revision, limit, crashLimit string) string {
	return `(fault_head is null or (coalesce((fault_builds -> ` + revision + `::text ->> 'count')::int, 0) < ` + limit +
		` and coalesce((fault_builds -> ` + revision + `::text ->> 'crashes')::int, 0) < ` + crashLimit + `)` +
		` or exists (select 1 ` + driverDecisionRows + ` and seq > fault_head))`
}

func (l *PG) RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error {
	if failedAt > head {
		return nil
	}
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
		err := tx.QueryRow(ctx, pg.Write(`with locked as materialized (
				select head_seq, lease_epoch, lease_expires_at, quarantined, fault_epoch, fault_head, fault_builds,
					`+driverHead+` as driver_head
				from sessions where id = $1 for no key update
			), at_point as materialized (
				select driver_head, case when fault_head = driver_head then fault_builds else '{}'::jsonb end as builds
				from locked where `+fence("$2", "clock_timestamp()")+` and driver_head <= $3 and head_seq >= $3
					and not quarantined and fault_epoch is distinct from $2
			), observed as (
				select driver_head, builds, case when builds -> $5::text ->> 'reason' = $4::text
					then (builds -> $5::text ->> 'count')::int + 1 else 1 end as failures from at_point
			), fault as (
				update sessions set fault_epoch = $2, fault_head = observed.driver_head, fault_reason = $4,
					fault_count = observed.failures, fault_builds = observed.builds ||
						jsonb_build_object($5::text, coalesce(observed.builds -> $5::text, '{}') ||
							jsonb_build_object('count', observed.failures, 'reason', $4::text))
				from observed where id = $1 returning fault_count
			)
			select fault_count from fault`, sid, epoch, head, reason, l.revision)).Scan(&count)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // A newer head or holder makes this observation stale.
		}
		if err != nil || count < sessionFaultLimit {
			return err
		}
		return l.setAside(ctx, tx, sid, epoch, failedAt, unreadable, reason)
	})
}

func (l *PG) setAside(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch, failedAt int64, unreadable bool, reason string) error {
	var parent *uuid.UUID
	if err := tx.QueryRow(ctx, pg.Write(`update sessions set quarantined = true, quarantined_at = clock_timestamp(),
			unreadable_at = case when $2::boolean then $3::bigint end,
			lease_owner = null, lease_build = null, lease_expires_at = clock_timestamp() where id = $1 returning parent_id`,
		sid, unreadable, failedAt)).Scan(&parent); err != nil {
		return err
	}
	// The executor already drains durable stop requests independently of any
	// session driver. Do not parse the damaged replay or invent a tool result.
	if _, err := tx.Exec(ctx, pg.Write(`insert into executor_stops (executor_id, session_id, call_id, epoch)
			select e.body ->> 'executor_id', s.id, e.call_id, s.lease_epoch
			from sessions s join events e on e.session_id = s.id
			where s.id = $1 and e.kind = 'tool_started' and e.author = 'executor' and e.body ->> 'executor_id' <> ''
			    and (e.call_id = any(s.open_calls) or e.body ->> 'namespace' = 'true')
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
}

// recordUncleanLease charges the build that held the expired lease, not the
// driver that discovered it. Acquire already holds the session row lock.
func (l *PG) recordUncleanLease(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch, driverSeq int64, build string) (bool, error) {
	const reason = "five leases ended uncleanly without a driver decision"
	var crashes int
	err := tx.QueryRow(ctx, pg.Write(`with prior as (
		select case when fault_head = $2 then fault_builds else '{}'::jsonb end as builds from sessions where id = $1
	), counted as (
		select builds, coalesce((builds -> $3::text ->> 'crashes')::int, 0) + 1 as crashes from prior
	)
	update sessions set fault_head = $2, fault_count = counted.crashes, fault_reason = $4,
		fault_builds = counted.builds || jsonb_build_object($3::text,
			coalesce(counted.builds -> $3::text, '{}') || jsonb_build_object('crashes', counted.crashes))
	from counted where id = $1 returning counted.crashes`, sid, driverSeq, build, reason)).Scan(&crashes)
	if err != nil || crashes < sessionCrashLimit || build != l.revision {
		return false, err
	}
	return true, l.setAside(ctx, tx, sid, epoch, 0, false, reason)
}

// Quarantine describes a session that is currently set aside.
type Quarantine struct {
	Session uuid.UUID
	Reason  string
	Since   *time.Time
	Builds  []string
	Last    QuarantineRelease
}

type QuarantineRelease struct {
	At                  *time.Time
	By, Note, LastFault string
}

const lastRelease = `select released_at, actor, note, fault_reason from session_quarantine_releases`

func (l *PG) LastQuarantineRelease(ctx context.Context, sid uuid.UUID) (QuarantineRelease, error) {
	var r QuarantineRelease
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(lastRelease+` where session_id = $1 order by id desc limit 1`, sid)).
			Scan(&r.At, &r.By, &r.Note, &r.LastFault)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return QuarantineRelease{}, nil
	}
	return r, err
}

// ListQuarantined does not acquire leases or read event bodies.
func (l *PG) ListQuarantined(ctx context.Context) ([]Quarantine, error) {
	var list []Quarantine
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		list = list[:0]
		rows, err := tx.Query(ctx, pg.Read(`select s.id, s.fault_reason, s.quarantined_at,
			array(select key from jsonb_each(s.fault_builds)
				where (value ->> 'count')::int >= $1 or (value ->> 'crashes')::int >= $2 order by key),
			r.released_at, coalesce(r.actor, ''), coalesce(r.note, ''), coalesce(r.fault_reason, '')
			from sessions s left join lateral (`+lastRelease+` where session_id = s.id order by id desc limit 1) r on true
			where s.quarantined order by s.id`, sessionFaultLimit, sessionCrashLimit))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var q Quarantine
			if err := rows.Scan(&q.Session, &q.Reason, &q.Since, &q.Builds, &q.Last.At, &q.Last.By, &q.Last.Note, &q.Last.LastFault); err != nil {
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
func (l *PG) ClearQuarantine(ctx context.Context, sid uuid.UUID, actor event.Actor, note string) error {
	if !actor.CanAct() || actor.Kind != event.ActorPerson {
		return errors.New("sessionlog: a quarantine release must name a person")
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`with cleared as (
			update sessions set quarantined = false, quarantined_at = null,
				fault_count = 0, fault_epoch = null, fault_head = null, fault_reason = null, fault_builds = '{}', unreadable_at = null
				where id = $1 and quarantined returning id, old.fault_reason
			)
			insert into session_quarantine_releases (session_id, actor, note, fault_reason)
				select id, $2, $3, fault_reason from cleared`, sid, actor.String(), note))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return missingOr(ctx, tx, sid, nil)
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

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

// Inputs recorded by a gateway, parent or child are not driver progress, nor is a model attempt
// that failed: a compaction that dies after each cut attempt commits one each time.
const driverDecisionRows = `from events where session_id = sessions.id and author = 'driver'
	and kind not in ('input','close_requested','cancel_requested','compact_requested','workspace_set')
	and not (kind = 'model_reply' and body ? 'fault')`
const driverHead = `coalesce((select seq ` + driverDecisionRows + ` order by seq desc limit 1), 0)`

// uncleanLease says, on a sessions row before an Acquire changes it, that the last lease ended
// without a release, a recorded fault or a driver decision, before its holder marked the session
// resumed: its holder's process may have died of the session. It reads driver_head, the driver
// head the Acquire computes.
const uncleanLease = `(lease_owner is not null and not lease_resumed and lease_build is not null
	and lease_driver_head = h.driver_head and fault_epoch is distinct from lease_epoch)`

// exhaustedEntry says that a fault_builds entry (key, value) used up either budget.
var exhaustedEntry = fmt.Sprintf(`((value ->> 'count')::int >= %d or (value ->> 'crashes')::int >= %d)`,
	sessionFaultLimit, sessionCrashLimit)

// keptBuilds is builds with only its exhausted entries: a new history starts every other count
// over, but a build that used up its tries stays out until an operator releases the session.
func keptBuilds(builds string) string {
	return `coalesce((select jsonb_object_agg(key, value) from jsonb_each(` + builds + `) where ` + exhaustedEntry + `), '{}'::jsonb)`
}

// unreadEntry says that the fault_builds entry marks a build that could not read the history at
// fault_head, and no driver decision followed: no reader of the newer layout handled it since.
func unreadEntry(entry string) string {
	return `(coalesce((` + entry + `) ? 'unreadable', false) and not exists (select 1 ` + driverDecisionRows + ` and seq > fault_head))`
}

// eligibleBuild says build revision may take the session: it used up neither budget and, for a
// driver, which reads the history (reader), the history that stopped the build did not change.
func eligibleBuild(revision, limit, crashLimit string, reader bool) string {
	unread := ""
	if reader {
		unread = ` and not ` + unreadEntry(`fault_builds -> `+revision+`::text`)
	}
	return `(fault_head is null or (coalesce((fault_builds -> ` + revision + `::text ->> 'count')::int, 0) < ` + limit +
		` and coalesce((fault_builds -> ` + revision + `::text ->> 'crashes')::int, 0) < ` + crashLimit + unread + `))`
}

// faultReason is reason as the log keeps it: valid UTF-8, without NUL, at most 512 bytes.
func faultReason(reason string) (string, error) {
	reason = strings.ToValidUTF8(strings.ReplaceAll(reason, "\x00", "�"), "�")
	if reason == "" {
		return "", errors.New("sessionlog: a session fault needs a reason")
	}
	const maxReasonBytes = 512
	if len(reason) > maxReasonBytes {
		n := maxReasonBytes
		for !utf8.RuneStart(reason[n]) {
			n--
		}
		reason = reason[:n]
	}
	return reason, nil
}

func (l *PG) RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error {
	if failedAt > head {
		return nil
	}
	reason, err := faultReason(reason)
	if err != nil {
		return err
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var count int
		err := tx.QueryRow(ctx, pg.Write(`with locked as materialized (
				select head_seq, lease_epoch, lease_expires_at, quarantined, fault_epoch, fault_head, fault_builds,
					`+driverHead+` as driver_head
				from sessions where id = $1 for no key update
			), at_point as materialized (
				select driver_head, case when fault_head = driver_head then fault_builds else `+keptBuilds("fault_builds")+` end as builds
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

// recordUncleanLease charges the build that held the expired lease of previousEpoch, not the
// driver that discovered it, and names the charge so that build's live driver can take it back
// (ForgetLostLease). Acquire already holds the session row lock.
func (l *PG) recordUncleanLease(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch, previousEpoch, driverSeq int64, build string) (bool, error) {
	const reason = "five leases ended uncleanly without a driver decision"
	var crashes int
	err := tx.QueryRow(ctx, pg.Write(`with prior as (
		select case when fault_head = $2 then fault_builds else `+keptBuilds("fault_builds")+` end as builds from sessions where id = $1
	), counted as (
		select builds, coalesce((builds -> $3::text ->> 'crashes')::int, 0) + 1 as crashes from prior
	)
	update sessions set fault_head = $2, fault_count = counted.crashes, fault_reason = $4,
		fault_charged_epoch = $5, fault_charged_count = counted.crashes,
		fault_builds = counted.builds || jsonb_build_object($3::text,
			coalesce(counted.builds -> $3::text, '{}') || jsonb_build_object('crashes', counted.crashes))
	from counted where id = $1 returning counted.crashes`, sid, driverSeq, build, reason, previousEpoch)).Scan(&crashes)
	if err != nil || crashes < sessionCrashLimit || build != l.revision {
		return false, err
	}
	return true, l.setAside(ctx, tx, sid, epoch, 0, false, reason)
}

// ForgetLostLease, before another driver took the session, clears the lease's build so its
// expiry charges nobody; after, it takes back the charge of that lease while this build's count
// still stands where the charge left it.
func (l *PG) ForgetLostLease(ctx context.Context, sid uuid.UUID, epoch int64) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update sessions set
			lease_build = case when lease_epoch = $2 then null else lease_build end,
			fault_builds = case when lease_epoch = $2 then fault_builds
				else jsonb_set(fault_builds, array[$3::text, 'crashes'], to_jsonb(fault_charged_count - 1)) end,
			fault_count = case when lease_epoch <> $2 and fault_count = fault_charged_count then fault_count - 1 else fault_count end,
			fault_charged_epoch = case when lease_epoch = $2 then fault_charged_epoch end
			where id = $1 and (lease_epoch = $2 or (fault_charged_epoch = $2
				and (fault_builds -> $3::text ->> 'crashes')::int = fault_charged_count))`, sid, epoch, l.revision))
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: forget the lost lease of %s at epoch %d: %w", sid, epoch, err)
	}
	return nil
}

// ReleaseUnreadable ends the lease of epoch as Release does, and keeps this build out of the
// session until a driver decision or an operator's release: it found an event or checkpoint layout
// of a later release. Nothing is counted; the session is not set aside.
func (l *PG) ReleaseUnreadable(ctx context.Context, sid uuid.UUID, epoch int64, reason string) error {
	reason, err := faultReason(reason)
	if err != nil {
		return err
	}
	return l.fencedUpdate(ctx, "release to a reader of a later layout", sid, epoch, `lease_owner = null, lease_build = null,
		lease_expires_at = clock_timestamp(), fault_head = `+driverHead+`,
		fault_builds = case when fault_head = `+driverHead+` then fault_builds else `+keptBuilds("fault_builds")+` end
			|| jsonb_build_object($3::text, jsonb_build_object('unreadable', $4::text)),
		fault_count = case when fault_epoch is distinct from lease_epoch then 0 else fault_count end`, l.revision, reason)
}

// Quarantine describes a session set aside, or one that a build used up its tries on, or could
// not read, and may not take until an operator releases it (Since is nil while another build may
// run it).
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

// ListQuarantined lists the sessions set aside and those a build may not take: it used up its
// tries, or found a layout of a later release that no reader of it handled since. It does not
// acquire leases or read event bodies.
func (l *PG) ListQuarantined(ctx context.Context) ([]Quarantine, error) {
	var list []Quarantine
	keptOut := exhaustedEntry + ` or ` + unreadEntry("value")
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		list = list[:0]
		rows, err := tx.Query(ctx, pg.Read(`select sessions.id, case when quarantined then coalesce(sessions.fault_reason, '')
				else coalesce((select value ->> 'unreadable' from jsonb_each(fault_builds) where `+unreadEntry("value")+` order by key limit 1),
					sessions.fault_reason, '') end,
			quarantined_at, array(select key from jsonb_each(fault_builds) where `+keptOut+` order by key),
			r.released_at, coalesce(r.actor, ''), coalesce(r.note, ''), coalesce(r.fault_reason, '')
			from sessions left join lateral (`+lastRelease+` where session_id = sessions.id order by id desc limit 1) r on true
			where quarantined or exists (select from jsonb_each(fault_builds) where `+keptOut+`) order by sessions.id`))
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

// ClearQuarantine uses the deployment's driver database role. It readmits every build, also one
// that used up its tries while another build ran the session, or one that could not read it. It
// does not discard input, settle calls or rewrite history. A driver next reconciles tool records
// under a new lease, treating a missing start record as uncertain.
func (l *PG) ClearQuarantine(ctx context.Context, sid uuid.UUID, actor event.Actor, note string) error {
	if !actor.CanAct() || actor.Kind != event.ActorPerson {
		return errors.New("sessionlog: a quarantine release must name a person")
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`with cleared as (
			update sessions set quarantined = false, quarantined_at = null,
				fault_count = 0, fault_epoch = null, fault_head = null, fault_reason = null, fault_builds = '{}', unreadable_at = null,
				fault_charged_epoch = null, fault_charged_count = null
				where id = $1 and (quarantined or exists (select from jsonb_each(fault_builds) where `+exhaustedEntry+` or value ? 'unreadable'))
				returning id, old.fault_reason
			)
			insert into session_quarantine_releases (session_id, actor, note, fault_reason)
				select id, $2, $3, coalesce(fault_reason, '') from cleared`, sid, actor.String(), note))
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

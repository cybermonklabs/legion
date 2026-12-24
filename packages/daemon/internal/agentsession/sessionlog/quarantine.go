package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Three observed failures allow two retries without letting every new driver
// retry the same history from scratch. Failed I/O never calls this method.
const sessionFaultLimit = 3

func (l *PG) RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head int64, reason string) error {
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
				select head_seq, lease_epoch, lease_expires_at, quarantined, fault_epoch
				from sessions where id = $1 for no key update
			), observed as materialized (
				select from locked where `+fence("$2", "clock_timestamp()")+` and head_seq = $3 and not quarantined
					and fault_epoch is distinct from $2
			), fault as (
				update sessions set fault_epoch = $2, fault_head = $3, fault_reason = $4,
					fault_count = case when fault_head = $3 and fault_reason = $4 then fault_count + 1 else 1 end
				where id = $1 and exists (select from observed) returning fault_count, parent_id
			)
			select fault_count, parent_id from fault`, sid, epoch, head, reason)).Scan(&count, &parent)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // A newer head or holder makes this observation stale.
		}
		if err != nil || count < sessionFaultLimit {
			return err
		}
		if _, err := tx.Exec(ctx, pg.Write(`update sessions set quarantined = true,
			lease_owner = null, lease_expires_at = clock_timestamp() where id = $1`, sid)); err != nil {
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
	})
}

// ClearQuarantine uses the deployment's driver database role. It does not
// discard input, settle calls or rewrite history. A driver next reconciles
// tool records under a new lease, treating a missing start record as uncertain.
func (l *PG) ClearQuarantine(ctx context.Context, sid uuid.UUID) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update sessions set quarantined = false,
			fault_count = 0, fault_epoch = null, fault_head = null, fault_reason = null where id = $1 and quarantined`, sid))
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

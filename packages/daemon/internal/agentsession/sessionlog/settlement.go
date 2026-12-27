package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func validateInputSource(ctx context.Context, tx pg.Tx, target uuid.UUID, actor event.Actor, in event.Input, lease *Held) error {
	if in.SettledBy != 0 {
		return fmt.Errorf("%w: settled_by is assigned by the log", ErrWriter)
	}
	if in.Source != event.SourceChildResult {
		if lease != nil || in.SourceCall != "" {
			return fmt.Errorf("%w: source lease and source call require a child result", ErrWriter)
		}
		return nil
	}
	if lease == nil || lease.Session == uuid.Nil || in.SourceCall == "" || actor.Kind != event.ActorSession || actor.ID != lease.Session.String() {
		return fmt.Errorf("%w: child result requires its source lease and call", ErrFenced)
	}
	var parent *uuid.UUID
	var live bool
	err := tx.QueryRow(ctx, pg.Write(`select parent_id, coalesce(lease_epoch = $2 and lease_expires_at > clock_timestamp(), false)
		from sessions where id = $1 for share`, lease.Session, lease.Epoch)).Scan(&parent, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFenced
	}
	if err != nil {
		return err
	}
	if !live || parent == nil || *parent != target {
		return ErrFenced
	}
	return nil
}

func duplicatePayloadMatches(ctx context.Context, tx pg.Tx, sid uuid.UUID, seq int64, ev event.Event) (bool, error) {
	var kind string
	var body []byte
	if err := tx.QueryRow(ctx, pg.Read(`select kind, body from events where session_id = $1 and seq = $2`, sid, seq)).Scan(&kind, &body); err != nil {
		return false, err
	}
	if kind != string(ev.Kind) {
		return false, nil
	}
	switch ev.Kind {
	case event.KindInput:
		var same bool
		err := tx.QueryRow(ctx, pg.Read(`select (body - array['wake','received_after','settled_by']::text[]) =
			($3::jsonb - array['wake','received_after','settled_by']::text[])
			from events where session_id = $1 and seq = $2`, sid, seq, string(ev.Body))).Scan(&same)
		return same, err
	case event.KindStopRequested:
		var old, incoming event.StopRequested
		if err := json.Unmarshal(body, &old); err != nil {
			return false, err
		}
		if err := json.Unmarshal(ev.Body, &incoming); err != nil {
			return false, err
		}
		return old.Reason == incoming.Reason && old.ReleaseWorkspace == incoming.ReleaseWorkspace, nil
	default:
		return true, nil
	}
}

func settledInput(ctx context.Context, tx pg.Tx, target uuid.UUID, head int64, in event.Input, lease *Held) (event.Input, bool, error) {
	mark := head
	if in.ReceivedAfter != nil {
		mark = *in.ReceivedAfter
		if mark < 0 {
			return in, false, fmt.Errorf("%w: received_after must not be negative", ErrWriter)
		}
	}
	in.ReceivedAfter = &mark
	in.SettledBy = 0
	var targetStop *int64
	if err := tx.QueryRow(ctx, pg.Read(`select min(seq) from events where session_id = $1 and kind = 'stop_requested' and seq > $2`, target, mark)).Scan(&targetStop); err != nil {
		return in, false, err
	}
	if in.Source != event.SourceChildResult {
		if targetStop != nil {
			in.SettledBy, in.Wake = *targetStop, false
			return in, true, nil
		}
		return in, false, nil
	}
	var start int64
	err := tx.QueryRow(ctx, pg.Read(`select seq from events where session_id = $1 and call_id = $2 and kind = 'tool_started'`, lease.Session, in.SourceCall)).Scan(&start)
	if errors.Is(err, pgx.ErrNoRows) {
		return in, false, fmt.Errorf("%w: source call has not started", ErrWriter)
	}
	if err != nil {
		return in, false, err
	}
	if targetStop != nil {
		in.SettledBy, in.Wake = *targetStop, false
		return in, true, nil
	}
	var sourceStop *int64
	if err := tx.QueryRow(ctx, pg.Read(`select min(stopped.seq) from events stopped
		where stopped.session_id = $1 and stopped.kind = 'stop_requested' and stopped.seq > $3
		and not exists (select 1 from events result where result.session_id = $1 and result.call_id = $2
			and result.kind = 'tool_result' and result.seq < stopped.seq)`, lease.Session, in.SourceCall, start)).Scan(&sourceStop); err != nil {
		return in, false, err
	}
	if sourceStop != nil {
		in.SettledBy, in.Wake = *sourceStop, false
		return in, true, nil
	}
	return in, false, nil
}

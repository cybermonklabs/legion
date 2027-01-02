package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type ReplayHead struct {
	ID               uuid.UUID
	HeadSeq          int64
	CheckpointSeq    int64
	UnreadableAt     int64
	QuarantineReason string
}

type ReplayStart struct {
	Head        ReplayHead
	Checkpoint  *event.Event
	CoversToSeq int64
}

type Replay struct {
	log           *PG
	sid           uuid.UUID
	upper         int64
	cursor        int64
	schemaVersion int64
	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	closed        bool
}

func (l *PG) OpenReplay(ctx context.Context, sid uuid.UUID, afterSeq *int64) (*Replay, ReplayStart, error) {
	var start ReplayStart
	var upper, cursor, schemaVersion int64
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		start = ReplayStart{}
		if err := tx.QueryRow(ctx, pg.Read(`select coalesce(max(version), 0) from schema_version`)).Scan(&schemaVersion); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, pg.Read(`select id, head_seq, checkpoint_seq,
			case when quarantined then coalesce(unreadable_at, 0) else 0 end,
			case when `+effectiveQuarantine+` then fault_reason else '' end
			from sessions where id = $1`, sid)).Scan(&start.Head.ID, &start.Head.HeadSeq,
			&start.Head.CheckpointSeq, &start.Head.UnreadableAt, &start.Head.QuarantineReason)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		if err != nil {
			return err
		}
		upper = start.Head.HeadSeq
		if start.Head.UnreadableAt > 0 && start.Head.UnreadableAt <= upper {
			upper = start.Head.UnreadableAt - 1
		}
		var checkpointSeq, covers int64
		if start.Head.CheckpointSeq > 0 {
			if start.Head.CheckpointSeq <= upper {
				err = tx.QueryRow(ctx, pg.Read(`select seq, coalesce((body ->> 'covers_to_seq')::bigint, 0)
					from events where session_id = $1 and seq = $2 and kind = 'checkpoint'`, sid, start.Head.CheckpointSeq)).Scan(&checkpointSeq, &covers)
			} else {
				err = tx.QueryRow(ctx, pg.Read(`select seq, coalesce((body ->> 'covers_to_seq')::bigint, 0)
					from events where session_id = $1 and seq <= $2 and kind = 'checkpoint' order by seq desc limit 1`, sid, upper)).Scan(&checkpointSeq, &covers)
			}
			if errors.Is(err, pgx.ErrNoRows) && start.Head.CheckpointSeq <= upper {
				return fmt.Errorf("%w: checkpoint %d is absent", ErrHistory, start.Head.CheckpointSeq)
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if covers < 0 || checkpointSeq > 0 && covers >= checkpointSeq {
			return fmt.Errorf("%w: checkpoint %d covers invalid seq %d", ErrHistory, checkpointSeq, covers)
		}
		start.CoversToSeq = covers
		cursor = covers
		if afterSeq != nil && *afterSeq >= 0 && *afterSeq >= covers {
			cursor = *afterSeq
		} else if checkpointSeq > 0 {
			events, _, err := queryEvents(ctx, tx, `seq = $2`, sid, checkpointSeq)
			if err != nil {
				return err
			}
			if len(events) != 1 {
				return fmt.Errorf("%w: checkpoint %d is absent", ErrHistory, checkpointSeq)
			}
			start.Checkpoint = &events[0]
		}
		return nil
	})
	if err != nil {
		return nil, ReplayStart{}, fmt.Errorf("sessionlog: open replay %s: %w", sid, err)
	}
	cursorCtx, cancel := context.WithCancel(ctx)
	return &Replay{log: l, sid: sid, upper: upper, cursor: cursor, schemaVersion: schemaVersion, ctx: cursorCtx, cancel: cancel}, start, nil
}

func (r *Replay) Next(ctx context.Context) (event.Event, error) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return event.Event{}, errors.New("sessionlog: replay is closed")
	}
	if err := ctx.Err(); err != nil {
		return event.Event{}, err
	}
	if r.cursor >= r.upper {
		return event.Event{}, io.EOF
	}
	var found []event.Event
	err := r.log.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		var version int64
		if err := tx.QueryRow(ctx, pg.Read(`select coalesce(max(version), 0) from schema_version`)).Scan(&version); err != nil {
			return err
		}
		if version != r.schemaVersion {
			return ErrReplayChanged
		}
		var err error
		found, _, err = queryEvents(ctx, tx, `seq > $2 and seq <= $3 and kind <> 'checkpoint' order by seq limit 1`, r.sid, r.cursor, r.upper)
		return err
	})
	if err != nil {
		return event.Event{}, fmt.Errorf("sessionlog: replay %s: %w", r.sid, err)
	}
	if len(found) == 0 {
		r.cursor = r.upper
		return event.Event{}, io.EOF
	}
	r.cursor = found[0].Seq
	return found[0], nil
}

func (r *Replay) Close() error {
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return nil
}

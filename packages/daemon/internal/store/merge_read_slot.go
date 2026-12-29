package store

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/jackc/pgx/v5"
)

type MergeReadSlot struct {
	session *pg.Session
}

func (p *Pool) TakeMergeReadSlot(ctx context.Context) (*MergeReadSlot, bool, error) {
	session, err := p.pg.Session(ctx)
	if err != nil {
		return nil, false, err
	}
	taken, err := session.TryLock(ctx, pg.KeyMergeRead)
	if err != nil {
		session.Close(ctx)
		return nil, false, fmt.Errorf("take the merge read's slot: %w", err)
	}
	if !taken {
		session.Release(ctx)
		return nil, false, nil
	}
	return &MergeReadSlot{session: session}, true, nil
}

func (s *MergeReadSlot) Transact(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return s.session.Transact(ctx, write)
}

func (s *MergeReadSlot) Release(ctx context.Context) {
	session := s.session
	if session == nil {
		return
	}
	s.session = nil
	if ctx.Err() != nil {
		session.Close(ctx)
		return
	}
	unlocked, err := session.Unlock(ctx, pg.KeyMergeRead)
	if err != nil || !unlocked {
		slog.Warn("store: the merge read's slot did not unlock, so its connection is closed, which gives the lock back; where the session had ended, the lock ended before the request did and another holder may have taken the slot",
			"unlocked", unlocked, "error", err)
		session.Close(ctx)
		return
	}
	session.Release(ctx)
}

func CheckpointMergeRead(ctx context.Context, tx pgx.Tx, id int64, lease string, progress json.RawMessage) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{progress}',
			($3::jsonb - 'refreshes') || coalesce(jsonb_strip_nulls(jsonb_build_object('refreshes', payload->'progress'->'refreshes')), '{}'::jsonb))
		where id = $1 and lease_token = $2 and kind = 'merge_read'`, id, lease, string(progress))
	if err != nil {
		return false, fmt.Errorf("save the progress of merge read row %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

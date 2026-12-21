package sessionlog

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func (l *PG) WriteFramed(ctx context.Context, sid uuid.UUID, epoch int64, ev event.Event, frames [][]byte) (int64, error) {
	if ev.Kind != event.KindCheckpoint {
		return 0, fmt.Errorf("sessionlog: attaching frames to %s: %w", ev.Kind, ErrWriter)
	}
	var seq int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		seqs, _, err := appendEvents(ctx, tx, sid, &epoch, leaseDoor, event.Actor{}, nil, AppendOpts{}, []event.Event{ev})
		if err != nil {
			return err
		}
		body, err := event.Decode[struct {
			Frames int `json:"frames"`
		}](ev.Body)
		if err != nil {
			return fmt.Errorf("%w: decode checkpoint frame count: %w", ErrWriter, err)
		}
		if body.Frames != len(frames) {
			return fmt.Errorf("%w: checkpoint names %d frames, got %d", ErrWriter, body.Frames, len(frames))
		}
		seq = seqs[0]
		if len(frames) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, pg.Write(`insert into checkpoint_frames (session_id, checkpoint_seq, n, png)
			select $1, $2, ordinality - 1, png from unnest($3::bytea[]) with ordinality as f(png, ordinality)`, sid, seq, frames))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: write framed checkpoint to %s at epoch %d: %w", sid, epoch, err)
	}
	return seq, nil
}

func (l *PG) Frames(ctx context.Context, sid uuid.UUID, checkpointSeq int64) ([][]byte, error) {
	var frames [][]byte
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		frames = nil
		rows, err := tx.Query(ctx, pg.Read(`select png from checkpoint_frames
			where session_id = $1 and checkpoint_seq = $2 order by n`, sid, checkpointSeq))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var frame []byte
			if err := rows.Scan(&frame); err != nil {
				return err
			}
			frames = append(frames, frame)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read frames of %s checkpoint %d: %w", sid, checkpointSeq, err)
	}
	return frames, nil
}

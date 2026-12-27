package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// AutomaticWindow is the input one automatic compaction worker reserved. A later outcome belongs
// to the reservation through its id; the window is what a repeat of the reservation must match.
type AutomaticWindow struct {
	HeadSeq     int64
	CoversToSeq int64
	Methods     []event.Method
	Digest      string
}

func (w AutomaticWindow) Same(o AutomaticWindow) bool {
	return w.HeadSeq == o.HeadSeq && w.CoversToSeq == o.CoversToSeq && w.Digest == o.Digest &&
		slices.Equal(w.Methods, o.Methods)
}

type AutomaticReservation struct {
	ID     uuid.UUID
	Epoch  int64
	Window AutomaticWindow
}

func (r AutomaticReservation) Same(o AutomaticReservation) bool {
	return r.ID == o.ID && r.Epoch == o.Epoch && r.Window.Same(o.Window)
}

type automaticState struct {
	held     *AutomaticReservation
	lastID   *uuid.UUID
	lastSeq  int64
	head     int64
	blockedT bool
}

// ReserveAutomaticCompaction admits one automatic compaction worker under the session's lock and
// the holder's live lease. A reservation of an earlier epoch is abandoned work: this call retires
// it with a sequence-zero compaction_failed, whose reason is stopping while a stop or hold blocks
// the session and interrupted otherwise. That record commits even when the call then refuses, so
// the refusal is decided inside the transaction and returned after it.
func (l *PG) ReserveAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, w AutomaticWindow) (AutomaticReservation, error) {
	if w.HeadSeq <= 0 || w.CoversToSeq <= 0 || w.CoversToSeq > w.HeadSeq || len(w.Methods) == 0 || w.Digest == "" {
		return AutomaticReservation{}, fmt.Errorf("%w: an automatic reservation names its head, its boundary, its ordered methods and its window", ErrWriter)
	}
	var taken AutomaticReservation
	var refused error
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		taken, refused = AutomaticReservation{}, nil
		st, err := lockAutomatic(ctx, tx, sid, epoch)
		if err != nil {
			return err
		}
		if st.held != nil && st.held.Epoch == epoch {
			if !st.held.Window.Same(w) {
				refused = ErrCompactionBusy
				return nil
			}
			taken = *st.held
			return nil
		}
		if st.held != nil {
			reason := event.ReasonInterrupted
			if st.blockedT {
				reason = event.ReasonStopping
			}
			seq, err := appendAutomaticFailure(ctx, tx, sid, epoch, reason)
			if err != nil {
				return err
			}
			if err := clearAutomatic(ctx, tx, sid); err != nil {
				return err
			}
			st.head = seq
		}
		switch {
		case st.blockedT:
			refused = ErrStopping
		case w.HeadSeq != st.head:
			refused = fmt.Errorf("%w: the window names head %d, the session's head is %d", ErrRecapture, w.HeadSeq, st.head)
		default:
			taken = AutomaticReservation{ID: uuid.New(), Epoch: epoch, Window: w}
			return setAutomatic(ctx, tx, sid, taken)
		}
		return nil
	})
	if err == nil {
		err = refused
	}
	if err != nil {
		return AutomaticReservation{}, fmt.Errorf("sessionlog: reserve automatic compaction of %s at epoch %d: %w", sid, epoch, err)
	}
	return taken, nil
}

// CommitAutomaticCompaction writes the reserved worker's outcome and clears its reservation in
// one transaction. A repeat of a committed outcome writes nothing and answers the sequence it
// took; any other reservation id is ErrStaleCompaction.
func (l *PG) CommitAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID, ev event.Event) (int64, error) {
	if ev.Kind != event.KindCheckpoint && ev.Kind != event.KindCompactionFailed {
		return 0, fmt.Errorf("%w: an automatic outcome is a checkpoint or a compaction_failed, not %s", ErrWriter, ev.Kind)
	}
	seq, err := l.settleAutomatic(ctx, sid, epoch, id, func(ctx context.Context, tx pg.Tx) (int64, error) {
		seqs, _, err := appendEvents(ctx, tx, sid, &epoch, leaseDoor, event.Actor{}, nil, AppendOpts{}, []event.Event{ev})
		if err != nil {
			return 0, err
		}
		return seqs[0], nil
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: commit automatic compaction %s of %s: %w", id, sid, err)
	}
	return seq, nil
}

// AbandonAutomaticCompaction retires a reservation whose work will not finish: its reason is
// stopping while the session is blocked and interrupted otherwise. It ends no turn and settles
// no manual request.
func (l *PG) AbandonAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID) (int64, error) {
	seq, err := l.settleAutomatic(ctx, sid, epoch, id, func(ctx context.Context, tx pg.Tx) (int64, error) {
		blocked, err := sessionBlocked(ctx, tx, sid)
		if err != nil {
			return 0, err
		}
		reason := event.ReasonInterrupted
		if blocked {
			reason = event.ReasonStopping
		}
		return appendAutomaticFailure(ctx, tx, sid, epoch, reason)
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: abandon automatic compaction %s of %s: %w", id, sid, err)
	}
	return seq, nil
}

func (l *PG) settleAutomatic(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID, write func(context.Context, pg.Tx) (int64, error)) (int64, error) {
	if id == uuid.Nil {
		return 0, fmt.Errorf("%w: an automatic outcome names its reservation", ErrWriter)
	}
	var seq int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		st, err := lockAutomatic(ctx, tx, sid, epoch)
		if err != nil {
			return err
		}
		if st.lastID != nil && *st.lastID == id {
			seq = st.lastSeq
			return nil
		}
		if st.held == nil || st.held.ID != id {
			return ErrStaleCompaction
		}
		if seq, err = write(ctx, tx); err != nil {
			return err
		}
		return clearAutomaticWithReceipt(ctx, tx, sid, id, seq)
	})
	return seq, err
}

func appendAutomaticFailure(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch int64, reason string) (int64, error) {
	ev, err := event.New(event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{Reason: reason})
	if err != nil {
		return 0, err
	}
	seqs, _, err := appendEvents(ctx, tx, sid, &epoch, leaseDoor, event.Actor{}, nil, AppendOpts{}, []event.Event{ev})
	if err != nil {
		return 0, err
	}
	return seqs[0], nil
}

func lockAutomatic(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch int64) (automaticState, error) {
	var st automaticState
	var id *uuid.UUID
	var held AutomaticReservation
	var methods []string
	err := tx.QueryRow(ctx, pg.Write(`with locked as materialized (
			select head_seq, auto_compact_id, auto_compact_epoch, auto_compact_head, auto_compact_covers,
				auto_compact_methods, auto_compact_digest, auto_compact_last_id, auto_compact_last_seq,
				lease_epoch, lease_expires_at
			from sessions where id = $1 for no key update
		)
		select head_seq, auto_compact_id, auto_compact_epoch, auto_compact_head, auto_compact_covers,
			auto_compact_methods, auto_compact_digest, auto_compact_last_id, auto_compact_last_seq
		from locked where `+fence("$2", "clock_timestamp()"), sid, epoch)).Scan(
		&st.head, &id, &held.Epoch, &held.Window.HeadSeq, &held.Window.CoversToSeq, &methods,
		&held.Window.Digest, &st.lastID, &st.lastSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return automaticState{}, missingOr(ctx, tx, sid, ErrFenced)
	}
	if err != nil {
		return automaticState{}, err
	}
	if id != nil {
		held.ID = *id
		held.Window.Methods = make([]event.Method, 0, len(methods))
		for _, m := range methods {
			held.Window.Methods = append(held.Window.Methods, event.Method(m))
		}
		st.held = &held
	}
	if st.blockedT, err = sessionBlocked(ctx, tx, sid); err != nil {
		return automaticState{}, err
	}
	return st, nil
}

func setAutomatic(ctx context.Context, tx pg.Tx, sid uuid.UUID, r AutomaticReservation) error {
	methods := make([]string, 0, len(r.Window.Methods))
	for _, m := range r.Window.Methods {
		methods = append(methods, string(m))
	}
	_, err := tx.Exec(ctx, pg.Write(`update sessions set auto_compact_id = $2, auto_compact_epoch = $3,
			auto_compact_head = $4, auto_compact_covers = $5, auto_compact_methods = $6, auto_compact_digest = $7
		where id = $1`, sid, r.ID, r.Epoch, r.Window.HeadSeq, r.Window.CoversToSeq, methods, r.Window.Digest))
	return err
}

func clearAutomatic(ctx context.Context, tx pg.Tx, sid uuid.UUID) error {
	_, err := tx.Exec(ctx, pg.Write(`update sessions set auto_compact_id = null, auto_compact_epoch = 0,
			auto_compact_head = 0, auto_compact_covers = 0, auto_compact_methods = '{}', auto_compact_digest = ''
		where id = $1`, sid))
	return err
}

func clearAutomaticWithReceipt(ctx context.Context, tx pg.Tx, sid uuid.UUID, id uuid.UUID, seq int64) error {
	_, err := tx.Exec(ctx, pg.Write(`update sessions set auto_compact_id = null, auto_compact_epoch = 0,
			auto_compact_head = 0, auto_compact_covers = 0, auto_compact_methods = '{}', auto_compact_digest = '',
			auto_compact_last_id = $2, auto_compact_last_seq = $3
		where id = $1`, sid, id, seq))
	return err
}

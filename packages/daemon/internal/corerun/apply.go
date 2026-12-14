package corerun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Apply applies e under key to subject's state in one transaction, joining one already open on ctx,
// or answers the result stored for key when an earlier apply spent it.
func (r *Runner[S, E, F]) Apply(ctx context.Context, subject, key string, e E) (Result[F], error) {
	if subject == "" || key == "" {
		return Result[F]{}, fmt.Errorf("apply a %s event: it needs a subject and a key", r.core.Name())
	}
	var result Result[F]
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.lock(ctx, tx, subject)
		if err != nil {
			return err
		}
		result, err = r.apply(ctx, tx, subject, key, e, held)
		return err
	})
	if err != nil {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, err)
	}
	return result, nil
}

// Sweep delivers every kept deadline due at runner time, earliest first, each in a transaction of
// its own, and answers how many it delivered. The daemon runs it at boot and on each sweep after.
func (r *Runner[S, E, F]) Sweep(ctx context.Context) (int, error) {
	now := r.now()
	due, err := store.ReadOnly(ctx, r.pool, "read the due deadlines", func(ctx context.Context, tx pgx.Tx) ([]deadline, error) {
		rows, err := tx.Query(ctx, `select e.subject, e.id from core_effects e
			join core_subjects s on s.core = e.core and s.subject = e.subject
			where e.core = $1 and e.due <> 0 and e.due <= greatest(s.now, $2)
			order by e.due, e.subject, e.id`, r.core.Name(), now)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[deadline])
	})
	if err != nil {
		return 0, fmt.Errorf("sweep the %s deadlines: %w", r.core.Name(), err)
	}
	delivered := 0
	for _, d := range due {
		ok, err := r.deliver(ctx, d)
		if err != nil {
			return delivered, fmt.Errorf("deliver %s deadline %d of %s: %w", r.core.Name(), d.ID, d.Subject, err)
		}
		if ok {
			delivered++
		}
	}
	return delivered, nil
}

// Subjects is every subject the runner holds state of for its core, by subject. The daemon applies
// its boot's restart to each.
func (r *Runner[S, E, F]) Subjects(ctx context.Context) ([]string, error) {
	subjects, err := store.ReadOnly(ctx, r.pool, "read the subjects", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select subject from core_subjects where core = $1 order by subject`, r.core.Name())
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
	if err != nil {
		return nil, fmt.Errorf("read the %s subjects: %w", r.core.Name(), err)
	}
	return subjects, nil
}

type deadline struct {
	Subject string
	ID      core.EffectID
}

// deliver applies d's delivery under the key deadline:<id>, if d is still kept once its subject is
// locked: a result naming it, or another sweep's delivery, may have ended it since it was read.
func (r *Runner[S, E, F]) deliver(ctx context.Context, d deadline) (bool, error) {
	delivered := false
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.lock(ctx, tx, d.Subject)
		if err != nil {
			return err
		}
		var body []byte
		err = tx.QueryRow(ctx, `select effect from core_effects where core = $1 and subject = $2 and id = $3 and due <> 0`,
			r.core.Name(), d.Subject, d.ID).Scan(&body)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var f F
		if err := json.Unmarshal(body, &f); err != nil {
			return fmt.Errorf("decode the kept deadline: %w", err)
		}
		result, err := r.apply(ctx, tx, d.Subject, "deadline:"+strconv.FormatInt(int64(d.ID), 10), r.core.Deliver(f), held)
		delivered = err == nil && !result.Repeat
		return err
	})
	return delivered, err
}

// held is what core_subjects holds of a subject, read under its row's lock.
type held struct {
	now    core.Time
	minted core.EffectID
}

func (r *Runner[S, E, F]) lock(ctx context.Context, tx pgx.Tx, subject string) (held, error) {
	if _, err := tx.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, 0, 0)
		on conflict (core, subject) do nothing`, r.core.Name(), subject); err != nil {
		return held{}, fmt.Errorf("record the subject: %w", err)
	}
	var h held
	if err := tx.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2 for update`,
		r.core.Name(), subject).Scan(&h.now, &h.minted); err != nil {
		return held{}, fmt.Errorf("lock the subject: %w", err)
	}
	return h, nil
}

func (r *Runner[S, E, F]) apply(ctx context.Context, tx pgx.Tx, subject, key string, e E, h held) (Result[F], error) {
	name := r.core.Name()
	var at core.Time
	var stored []byte
	err := tx.QueryRow(ctx, `select at, effects from core_events where core = $1 and subject = $2 and key = $3`,
		name, subject, key).Scan(&at, &stored)
	if err == nil {
		var effects []F
		if err := json.Unmarshal(stored, &effects); err != nil {
			return Result[F]{}, fmt.Errorf("decode the stored result: %w", err)
		}
		return Result[F]{At: at, Effects: effects, Repeat: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Result[F]{}, fmt.Errorf("read whether the key is spent: %w", err)
	}

	kept, err := r.kept(ctx, tx, subject)
	if err != nil {
		return Result[F]{}, err
	}
	at = max(h.now, r.now())
	settler, settles := r.core.(Settler)
	if settles {
		ctx = settler.OpenFact(ctx)
	}
	was, err := r.core.Load(ctx, tx, subject, e, Kept[F]{Now: h.now, Minted: h.minted, Effects: kept})
	if err != nil {
		return Result[F]{}, fmt.Errorf("load the state: %w", err)
	}
	next, effects := r.step(was, r.core.At(e, at))
	views := make([]Effect, len(effects))
	for i, f := range effects {
		views[i] = r.core.Effect(f)
	}
	minted := r.core.Minted(next)
	if err := mintedInOrder(h.minted, views, minted); err != nil {
		return Result[F]{}, err
	}
	if err := r.core.Save(ctx, tx, subject, was, next); err != nil {
		return Result[F]{}, fmt.Errorf("save the next state: %w", err)
	}
	if err := r.end(ctx, tx, subject, r.core.Names(e)); err != nil {
		return Result[F]{}, err
	}
	for i, f := range effects {
		view := views[i]
		if err := r.end(ctx, tx, subject, view.Ends); err != nil {
			return Result[F]{}, err
		}
		if view.Carry {
			if err := r.core.Carry(ctx, tx, subject, at, f); err != nil {
				return Result[F]{}, fmt.Errorf("carry effect %d (%s): %w", view.ID, view.Kind, err)
			}
		}
		if view.Keep {
			body, err := json.Marshal(f)
			if err != nil {
				return Result[F]{}, fmt.Errorf("encode effect %d (%s): %w", view.ID, view.Kind, err)
			}
			if _, err := tx.Exec(ctx, `insert into core_effects (core, subject, id, kind, due, effect) values ($1, $2, $3, $4, $5, $6)`,
				name, subject, view.ID, view.Kind, view.Due, body); err != nil {
				return Result[F]{}, fmt.Errorf("keep effect %d (%s): %w", view.ID, view.Kind, err)
			}
		}
	}
	if settles {
		if err := settler.SettleFact(ctx, tx); err != nil {
			return Result[F]{}, fmt.Errorf("settle the apply: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `update core_subjects set now = $3, minted = $4 where core = $1 and subject = $2`,
		name, subject, at, minted); err != nil {
		return Result[F]{}, fmt.Errorf("record the subject's time and minted id: %w", err)
	}
	spent := r.core.Spent(e, was, next)
	if spent {
		body, err := json.Marshal(effects)
		if err != nil {
			return Result[F]{}, fmt.Errorf("encode the result: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_events (core, subject, key, at, effects) values ($1, $2, $3, $4, $5)`,
			name, subject, key, at, body); err != nil {
			return Result[F]{}, fmt.Errorf("spend the key: %w", err)
		}
	}
	return Result[F]{At: at, Effects: effects, Spent: spent}, nil
}

// mintedInOrder refuses effects whose ids do not rise from stored, the last id the subject's state
// minted before the step, to minted, the next state's: a reused id would name two effects.
func mintedInOrder(stored core.EffectID, views []Effect, minted core.EffectID) error {
	last := stored
	for _, v := range views {
		if v.ID <= last {
			return fmt.Errorf("the step emitted effect %d (%s) at or below id %d, which the subject minted already", v.ID, v.Kind, last)
		}
		last = v.ID
	}
	if minted < last {
		return fmt.Errorf("the next state's last minted id %d is below id %d, which the step emitted or the subject minted", minted, last)
	}
	return nil
}

// end deletes the kept effect id of subject, which an event names or an effect settles; 0 is none.
func (r *Runner[S, E, F]) end(ctx context.Context, tx pgx.Tx, subject string, id core.EffectID) error {
	if id == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from core_effects where core = $1 and subject = $2 and id = $3`, r.core.Name(), subject, id); err != nil {
		return fmt.Errorf("end kept effect %d: %w", id, err)
	}
	return nil
}

func (r *Runner[S, E, F]) kept(ctx context.Context, tx pgx.Tx, subject string) ([]F, error) {
	rows, err := tx.Query(ctx, `select effect from core_effects where core = $1 and subject = $2 order by id`, r.core.Name(), subject)
	if err != nil {
		return nil, fmt.Errorf("read the kept effects: %w", err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, fmt.Errorf("read the kept effects: %w", err)
	}
	kept := make([]F, len(bodies))
	for i, body := range bodies {
		if err := json.Unmarshal(body, &kept[i]); err != nil {
			return nil, fmt.Errorf("decode a kept effect: %w", err)
		}
	}
	return kept, nil
}

func (r *Runner[S, E, F]) now() core.Time { return core.Time(r.clock.Now().UnixMilli()) }

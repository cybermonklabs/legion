package corerun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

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
	release, err := r.factTurn(ctx)
	if err != nil {
		return Result[F]{}, err
	}
	defer release()
	var result Result[F]
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		store.OnCommit(ctx, release)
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

// errApplyInOutsideScope refuses an ApplyIn whose ctx carries no open transaction's commit scope:
// the commit hooks of its carriers would have no commit to wait on.
var errApplyInOutsideScope = errors.New("corerun: ApplyIn needs ctx to carry its transaction's commit scope (store.Transact)")

// ApplyIn is Apply in tx, the transaction the caller holds open on ctx, for a caller that holds a
// transaction but not the pool it was opened on, such as a fact's handler or its settle
// (intake.Settler): it takes the project lock and the subject lock Apply takes, in tx, so two
// applies of one subject serialize as Apply's do, and it applies e under key as Apply does, or
// answers the result stored for key. It settles as Apply does (Settler), in the caller's fact where
// ctx holds one. A carrier of subject may apply to subject again in tx: the subject's minted id is
// recorded before the carriers run, so the inner apply mints after the outer one. ctx must carry
// tx's commit scope (store.Transact), so the hooks its carriers register wait on that
// transaction's commit. A failed apply leaves tx to its caller, whose transaction it fails.
func (r *Runner[S, E, F]) ApplyIn(ctx context.Context, tx pgx.Tx, subject, key string, e E) (Result[F], error) {
	if subject == "" || key == "" {
		return Result[F]{}, fmt.Errorf("apply a %s event: it needs a subject and a key", r.core.Name())
	}
	if !store.CommitScoped(ctx) {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, errApplyInOutsideScope)
	}
	held, err := r.lock(ctx, tx, subject)
	if err != nil {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, err)
	}
	result, err := r.apply(ctx, tx, subject, key, e, held)
	if err != nil {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, err)
	}
	return result, nil
}

// factTurn mirrors intake's pool turn for a composed transaction that is not
// already inside a fact. Releasing at commit prevents a later commit hook from
// holding the pool's next fact; defer also releases on rollback or unknown outcome.
func (r *Runner[S, E, F]) factTurn(ctx context.Context) (func(), error) {
	noop := func() {}
	if r.composed == nil || store.CommitScoped(ctx) {
		return noop, nil
	}
	turns, ok := r.pool.(interface {
		FactTurn(context.Context) (func(), error)
	})
	if !ok {
		return noop, nil
	}
	release, err := turns.FactTurn(ctx)
	if err != nil {
		return noop, fmt.Errorf("wait for the composed fact turn: %w", err)
	}
	return sync.OnceFunc(release), nil
}

// Sweep delivers every kept deadline due at runner time of a subject the runner holds (Owning),
// earliest first, each in a transaction of its own, then, for a composed core that is a
// PointSource, every obligation point due of such a subject, and answers how many it delivered.
// The daemon sweeps at boot, after the restart, and every minute after (internal/daemon's
// workflowRuntime.sweepCore).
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
		if !r.owned(d.Subject) {
			continue
		}
		ok, err := r.deliver(ctx, d)
		if err != nil {
			return delivered, fmt.Errorf("deliver %s deadline %d of %s: %w", r.core.Name(), d.ID, d.Subject, err)
		}
		if ok {
			delivered++
		}
	}
	if _, ok := r.core.(PointSource[E]); ok && r.composed != nil {
		n, err := r.sweepPoints(ctx, now)
		delivered += n
		if err != nil {
			return delivered, err
		}
	}
	return delivered, nil
}

// Subjects is every subject the runner holds state of for its core and holds (Owning), by subject.
// The daemon applies its boot's restart to each.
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
	subjects = slices.DeleteFunc(subjects, func(subject string) bool { return !r.owned(subject) })
	return subjects, nil
}

// NextDue is how long from runner time until the earliest kept deadline, or, for a composed core
// that is a PointSource, the earliest obligation point, of a subject the runner holds (Owning) is
// due, and whether there is one. One already due answers zero or less. The daemon arms its timer
// for it, so Sweep delivers each at its due time (internal/daemon's workflowRuntime.wakeAtCorePoints).
func (r *Runner[S, E, F]) NextDue(ctx context.Context) (time.Duration, bool, error) {
	now := r.now()
	_, points := r.core.(PointSource[E])
	points = points && r.composed != nil
	due, err := store.ReadOnly(ctx, r.pool, "read the next due time", func(ctx context.Context, tx pgx.Tx) ([]deadlineDue, error) {
		query := nextDueKept
		if points {
			query = nextDueKeptAndPoints
		}
		rows, err := tx.Query(ctx, query, r.core.Name())
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[deadlineDue])
	})
	if err != nil {
		return 0, false, fmt.Errorf("read the next due time of %s: %w", r.core.Name(), err)
	}
	for _, d := range due {
		if r.owned(d.Subject) {
			return time.Duration(d.Due-now) * time.Millisecond, true, nil
		}
	}
	return 0, false, nil
}

// deadlineDue is a kept deadline's or a point's subject and due time (NextDue).
type deadlineDue struct {
	Subject string
	Due     core.Time
}

// The statements NextDue reads the next due time with: of the kept deadlines alone, and of the kept
// deadlines and the obligation points of a composed core that is a PointSource. Each is one constant
// text, so every statement the runner can send is a text the source names.
const (
	nextDueKept          = `select subject, due from core_effects where core = $1 and due <> 0 order by 2`
	nextDueKeptAndPoints = `select subject, due from core_effects where core = $1 and due <> 0
		union all select issue, due from core_obligation_points where core = $1 order by 2`
)

type deadline struct {
	Subject string
	ID      core.EffectID
}

type projectPoint struct {
	Project string
	Subject string
	ID      core.EffectID
}

func (r *Runner[S, E, F]) sweepPoints(ctx context.Context, now core.Time) (int, error) {
	points, err := store.ReadOnly(ctx, r.pool, "read due obligation points", func(ctx context.Context, tx pgx.Tx) ([]projectPoint, error) {
		rows, err := tx.Query(ctx, `select p.project, p.issue, p.id from core_obligation_points p
			join core_obligation_tables t on t.core = p.core and t.project = p.project
			where p.core = $1 and p.due <= greatest(t.now, $2)
			order by p.due, p.project, p.id`, r.core.Name(), now)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[projectPoint])
	})
	if err != nil {
		return 0, fmt.Errorf("read due obligation points: %w", err)
	}
	delivered := 0
	for _, point := range points {
		if !r.owned(point.Subject) {
			continue
		}
		ok, err := r.deliverPoint(ctx, point)
		if err != nil {
			return delivered, fmt.Errorf("deliver obligation point %d of %s: %w", point.ID, point.Subject, err)
		}
		if ok {
			delivered++
		}
	}
	return delivered, nil
}

func (r *Runner[S, E, F]) deliverPoint(ctx context.Context, point projectPoint) (bool, error) {
	release, err := r.factTurn(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	delivered := false
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		store.OnCommit(ctx, release)
		h, err := r.lock(ctx, tx, point.Subject)
		if err != nil {
			return err
		}
		source := r.core.(PointSource[E])
		event, due, err := source.PointEvent(ctx, tx, point.Project, point.Subject, point.ID, max(h.now, r.now()))
		if err != nil || !due {
			return err
		}
		result, err := r.apply(ctx, tx, point.Subject, "point:"+point.Project+":"+strconv.FormatInt(int64(point.ID), 10), event, h)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from core_obligation_points where core = $1 and project = $2 and id = $3`,
			r.core.Name(), point.Project, point.ID); err != nil {
			return err
		}
		delivered = !result.Repeat
		return nil
	})
	return delivered, err
}

// deliver applies d's delivery under the key deadline:<id>, if d is still kept once its subject is
// locked: a result naming it, or another sweep's delivery, may have ended it since it was read.
func (r *Runner[S, E, F]) deliver(ctx context.Context, d deadline) (bool, error) {
	release, err := r.factTurn(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	delivered := false
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		store.OnCommit(ctx, release)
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
	var compositionTime core.Time
	if c, ok := r.core.(ProjectLocker); ok && r.composed != nil {
		var err error
		compositionTime, err = c.LockComposition(ctx, tx, subject)
		if err != nil {
			return held{}, fmt.Errorf("lock the composition: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, 0, 0)
		on conflict (core, subject) do nothing`, r.core.Name(), subject); err != nil {
		return held{}, fmt.Errorf("record the subject: %w", err)
	}
	var h held
	if err := tx.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2 for update`,
		r.core.Name(), subject).Scan(&h.now, &h.minted); err != nil {
		return held{}, fmt.Errorf("lock the subject: %w", err)
	}
	h.now = max(h.now, compositionTime)
	return h, nil
}

// apply applies e under key to subject in tx, holding h. The subject's time and minted id are
// recorded before the effects are carried, so a carrier's apply to the same subject in tx mints
// after this apply's ids rather than over them.
func (r *Runner[S, E, F]) apply(ctx context.Context, tx pgx.Tx, subject, key string, e E, h held) (Result[F], error) {
	if r.applied != nil {
		store.OnCommit(ctx, r.applied)
	}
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

	at = max(h.now, r.now())
	event, source := r.core.At(e, at)
	settler, settles := r.core.(Settler)
	if settles {
		ctx = settler.OpenFact(ctx)
	}
	was, err := r.load(ctx, tx, subject, e, h)
	if err != nil {
		return Result[F]{}, err
	}
	var next S
	var effects []F
	if r.composed != nil {
		next, effects, err = r.composed.ComposedStep(ctx, tx, subject, was, event)
		if err != nil {
			return Result[F]{}, fmt.Errorf("step the composition: %w", err)
		}
	} else {
		next, effects = r.step(was, event)
	}
	views := make([]Effect, len(effects))
	for i, f := range effects {
		views[i] = r.core.Effect(f)
	}
	minted := r.core.Minted(next)
	if err := mintedInOrder(h.minted, views, minted); err != nil {
		return Result[F]{}, err
	}
	if c, ok := r.core.(TimedSaver[S]); ok {
		err = c.SaveAt(ctx, tx, subject, at, was, next)
	} else {
		err = r.core.Save(ctx, tx, subject, was, next)
	}
	if err != nil {
		return Result[F]{}, fmt.Errorf("save the next state: %w", err)
	}
	if _, err := tx.Exec(ctx, `update core_subjects set now = $3, minted = $4 where core = $1 and subject = $2`,
		name, subject, at, minted); err != nil {
		return Result[F]{}, fmt.Errorf("record the subject's time and minted id: %w", err)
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
	spent := r.core.Spent(e, was, next)
	if spent {
		body, err := json.Marshal(effects)
		if err != nil {
			return Result[F]{}, fmt.Errorf("encode the result: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_events (core, subject, key, at, source_at, effects) values ($1, $2, $3, $4, $5, $6)`,
			name, subject, key, at, source, body); err != nil {
			return Result[F]{}, fmt.Errorf("spend the key: %w", err)
		}
	}
	if settles {
		if err := settler.SettleFact(ctx, tx); err != nil {
			return Result[F]{}, fmt.Errorf("settle the apply: %w", err)
		}
	}
	return Result[F]{At: at, Effects: effects, Spent: spent}, nil
}

// mintedInOrder refuses effects whose ids do not rise from stored, the last id the subject's state
// minted before the step, to minted, the next state's: a reused id would name two effects.
func mintedInOrder(stored core.EffectID, views []Effect, minted core.EffectID) error {
	last := stored
	for _, v := range views {
		if v.Auxiliary {
			continue
		}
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

// StateIn is the state of subject the record holds in tx for e, loaded as an apply of e loads it
// (load), its kept effects among it, and written nowhere: no lock, no subject row, no key. It is
// what a caller judges an event on before a transaction of its own applies it (a read-only
// transaction among them). A subject the runner has not yet recorded is read at time 0 with no id
// minted.
func (r *Runner[S, E, F]) StateIn(ctx context.Context, tx pgx.Tx, subject string, e E) (S, error) {
	var h held
	err := tx.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2`, r.core.Name(), subject).
		Scan(&h.now, &h.minted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		var zero S
		return zero, fmt.Errorf("read the subject: %w", err)
	}
	return r.load(ctx, tx, subject, e, h)
}

// load is the state of subject for e that the core loads from tx, holding h, with the effects the
// runner keeps for it: the one load an apply (apply) and a read of the state (StateIn) share.
func (r *Runner[S, E, F]) load(ctx context.Context, tx pgx.Tx, subject string, e E, h held) (S, error) {
	kept, err := r.kept(ctx, tx, subject)
	if err != nil {
		var zero S
		return zero, err
	}
	s, err := r.core.Load(ctx, tx, subject, e, Kept[F]{Now: h.now, Minted: h.minted, Effects: kept})
	if err != nil {
		return s, fmt.Errorf("load the state: %w", err)
	}
	return s, nil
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

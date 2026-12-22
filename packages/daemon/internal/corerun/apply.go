package corerun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Apply applies e under key to subject's state in one transaction, joining one already open on ctx,
// or answers the result stored for key when an earlier apply spent it.
func (r *Runner[S, E, F]) Apply(ctx context.Context, subject, key string, e E) (Result[F], error) {
	return r.ApplyJudged(ctx, subject, key, e, nil)
}

// ApplyJudged is Apply under keeps, a judge of the effects the apply's step emits. The apply steps
// as any apply does; where keeps answers false for those effects it saves, carries and spends
// nothing, rolls back what it wrote, and answers those effects as Judged; where keeps answers true,
// or is nil, it is Apply. An apply its carriers make has no judge.
func (r *Runner[S, E, F]) ApplyJudged(ctx context.Context, subject, key string, e E, keeps func(effects []F) bool) (Result[F], error) {
	if subject == "" || key == "" {
		return Result[F]{}, fmt.Errorf("apply a %s event: it needs a subject and a key", r.core.Name())
	}
	release, err := r.factTurn(ctx)
	if err != nil {
		return Result[F]{}, err
	}
	defer release()
	var result Result[F]
	// The transaction takes the fact lock (r.lock serializes the composed fact), which needs a
	// connection counted in facts (pg.TakeLock), so it opens in that class, as intake.ApplyFact's.
	err = store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, release)
		held, err := r.lock(ctx, tx, subject)
		if err != nil {
			return err
		}
		result, err = r.apply(ctx, tx, subject, key, e, held, max(held.now, r.now()), keeps)
		if err == nil && result.Judged {
			return errJudged
		}
		return err
	})
	if errors.Is(err, errJudged) {
		return result, nil
	}
	if err != nil {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, err)
	}
	return result, nil
}

// errJudged rolls back the transaction of an apply its judge did not keep (ApplyJudged): the
// subject's row and what the core wrote before its step, which no later apply needs.
var errJudged = errors.New("corerun: the judge kept nothing of the apply")

// errApplyInOutsideScope refuses an ApplyIn whose ctx carries no open transaction's commit scope:
// the commit hooks of its carriers would have no commit to wait on.
var errApplyInOutsideScope = errors.New("corerun: ApplyIn needs ctx to carry its transaction's commit scope (store.Transact)")

// ApplyIn is Apply in tx, the transaction the caller holds open on ctx, for a caller that holds a
// transaction but not the pool it was opened on, such as a fact's handler or its settle
// (intake.Settler): it takes the project lock and the subject lock Apply takes, in tx, so two
// applies of one subject serialize as Apply's do, and it applies e under key as Apply does, or
// answers the result stored for key. It settles as Apply does (Core.SettleFact), in the caller's
// fact where ctx holds one. A carrier of subject may apply to subject again in tx: the subject's
// minted id is recorded before the carriers run, so the inner apply mints after the outer one. ctx
// must carry tx's commit scope (store.Transact), so the hooks its carriers register wait on that
// transaction's commit. A failed apply leaves tx to its caller, whose transaction it fails.
func (r *Runner[S, E, F]) ApplyIn(ctx context.Context, tx pgx.Tx, subject, key string, e E) (Result[F], error) {
	if subject == "" || key == "" {
		return Result[F]{}, fmt.Errorf("apply a %s event: it needs a subject and a key", r.core.Name())
	}
	if !pg.CommitScoped(ctx) {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, errApplyInOutsideScope)
	}
	held, err := r.lock(ctx, tx, subject)
	if err != nil {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, err)
	}
	result, err := r.apply(ctx, tx, subject, key, e, held, max(held.now, r.now()), nil)
	if err != nil {
		return Result[F]{}, fmt.Errorf("apply %s event %s of %s: %w", r.core.Name(), key, subject, err)
	}
	return result, nil
}

// factTurn mirrors intake's pool turn for a composed transaction that is not
// already inside a fact. Releasing at commit prevents a later commit hook from
// holding the pool's next fact; defer also releases on rollback or unknown outcome.
func (r *Runner[S, E, F]) factTurn(ctx context.Context) (func(), error) {
	if pg.CommitScoped(ctx) {
		return func() {}, nil
	}
	release, err := r.pool.FactTurn(ctx)
	if err != nil {
		return func() {}, fmt.Errorf("wait for the composed fact turn: %w", err)
	}
	return sync.OnceFunc(release), nil
}

// DeliverPoint applies the event of point p, which the outbox's core-point lane hands it once p is
// due (internal/daemon's outbox, record.CorePoint), under the key point:<project>:<id>, in a
// transaction of its own, and answers whether it applied it. It answers false, and applies nothing,
// where an earlier run of the same row spent the key before its lease lapsed, and where the core
// answers that p's obligation has ended (Core.PointEvent): the row then finishes with nothing done.
// It refuses a point the runner's time has not reached (ErrPointNotYetDue), and a point of a
// subject the core holds (HeldSubject, ErrPointHeld), which it steps nothing of until the hold
// ends; the outbox runs such a row again on its backoff.
func (r *Runner[S, E, F]) DeliverPoint(ctx context.Context, p Point) (bool, error) {
	release, err := r.factTurn(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	delivered := false
	err = store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, release)
		h, err := r.lock(ctx, tx, p.Issue)
		if err != nil {
			return err
		}
		now := max(h.now, r.now())
		if p.Due > now {
			return fmt.Errorf("%w: it is due at %d and the runner's time is %d", ErrPointNotYetDue, p.Due, now)
		}
		event, due, err := r.core.PointEvent(ctx, tx, p)
		if err != nil || !due {
			return err
		}
		result, err := r.apply(ctx, tx, p.Issue, "point:"+p.Project+":"+strconv.FormatInt(int64(p.ID), 10), event, h, now, nil)
		if err != nil {
			return err
		}
		if result.Held != "" {
			return fmt.Errorf("%w: %s", ErrPointHeld, result.Held)
		}
		delivered = !result.Repeat
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("deliver %s point %d of %s: %w", r.core.Name(), p.ID, p.Issue, err)
	}
	return delivered, nil
}

// held is what core_subjects holds of a subject, read under its row's lock.
type held struct {
	now    core.Time
	minted core.EffectID
}

func (r *Runner[S, E, F]) lock(ctx context.Context, tx pgx.Tx, subject string) (held, error) {
	compositionTime, err := r.core.LockComposition(ctx, tx, subject)
	if err != nil {
		return held{}, fmt.Errorf("lock the composition: %w", err)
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

// apply applies e under key to subject in tx at now, holding h. now is the time the caller read
// once, at or above the subject's: a point's delivery applies at the time its due check read, so
// a clock that steps back between the two applies no point below its due time. The subject's time
// and minted id are recorded before the effects are carried, so a carrier's apply to the same
// subject in tx mints after this apply's ids rather than over them. A load that refuses a subject
// the core holds (HeldSubject) steps, saves, carries and spends nothing: the apply settles its fact,
// so what the load wrote of the hold stands, and answers the hold's words (Result.Held).
// keeps, where not nil, judges the step's effects before anything is saved (ApplyJudged).
func (r *Runner[S, E, F]) apply(ctx context.Context, tx pgx.Tx, subject, key string, e E, h held, now core.Time, keeps func(effects []F) bool) (Result[F], error) {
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

	at = now
	event, source := r.core.At(e, at)
	ctx = r.core.OpenFact(ctx)
	was, err := r.load(ctx, tx, subject, e, h)
	if holding := (*HeldSubject)(nil); errors.As(err, &holding) {
		if err := r.core.SettleFact(ctx, tx); err != nil {
			return Result[F]{}, fmt.Errorf("settle the apply of a held subject: %w", err)
		}
		return Result[F]{At: at, Held: holding.Words}, nil
	}
	if err != nil {
		return Result[F]{}, err
	}
	next, effects, err := r.core.ComposedStep(ctx, tx, subject, was, event)
	if err != nil {
		return Result[F]{}, fmt.Errorf("step the composition: %w", err)
	}
	views := make([]Effect, len(effects))
	for i, f := range effects {
		views[i] = r.core.Effect(f)
	}
	minted := r.core.Minted(next)
	if err := mintedInOrder(h.minted, views, minted); err != nil {
		return Result[F]{}, err
	}
	if keeps != nil && !keeps(effects) {
		return Result[F]{At: at, Effects: effects, Judged: true}, nil
	}
	if err := r.core.SaveAt(ctx, tx, subject, at, was, next); err != nil {
		return Result[F]{}, fmt.Errorf("save the next state: %w", err)
	}
	if _, err := tx.Exec(ctx, `update core_subjects set now = $3, minted = $4 where core = $1 and subject = $2`,
		name, subject, at, minted); err != nil {
		return Result[F]{}, fmt.Errorf("record the subject's time and minted id: %w", err)
	}
	if err := r.end(ctx, tx, subject, r.core.Names(e)); err != nil {
		return Result[F]{}, err
	}
	// Every settled row goes and every kept effect is stored before the first carrier runs. Save
	// has already written each obligation the step opened, and a carrier may apply to subject again
	// in tx (ApplyIn): that apply's load must find each such obligation with its kept detail,
	// though an effect later in this step keeps it, and a row that apply settles must stay gone.
	for i, f := range effects {
		view := views[i]
		if err := r.end(ctx, tx, subject, view.Ends); err != nil {
			return Result[F]{}, err
		}
		if view.Keep {
			body, err := json.Marshal(f)
			if err != nil {
				return Result[F]{}, fmt.Errorf("encode effect %d (%s): %w", view.ID, view.Kind, err)
			}
			if _, err := tx.Exec(ctx, `insert into core_effects (core, subject, id, kind, effect) values ($1, $2, $3, $4, $5)`,
				name, subject, view.ID, view.Kind, body); err != nil {
				return Result[F]{}, fmt.Errorf("keep effect %d (%s): %w", view.ID, view.Kind, err)
			}
		}
	}
	for i, f := range effects {
		if view := views[i]; view.Carry {
			if err := r.core.Carry(ctx, tx, subject, at, f); err != nil {
				return Result[F]{}, fmt.Errorf("carry effect %d (%s): %w", view.ID, view.Kind, err)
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
	if err := r.core.SettleFact(ctx, tx); err != nil {
		return Result[F]{}, fmt.Errorf("settle the apply: %w", err)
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
// (load), its kept effects among it. The runner writes nothing for it: no lock, no subject row, no
// key; the core's Load may still write (workflowcore's Load writes the hold of a subject held for
// its sinks, and refuses). It is what a caller judges an event on before a transaction of its own
// applies it (a read-only transaction among them). A subject the runner has not yet recorded is
// read at time 0 with no id minted.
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

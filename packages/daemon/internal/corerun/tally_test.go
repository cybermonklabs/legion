package corerun_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_corerun_test", m.Run)) }

// The tally core is the smallest core that has every kind of effect the runner handles: an answer
// it neither carries nor keeps, an ask it carries into a queue and keeps until its result names it
// or a withdrawal settles it, and a timer it keeps until its due time. Its state is its own table,
// as a core's is.

type tallyState struct {
	Total  int64
	Minted core.EffectID
	Asked  []core.EffectID
	Fired  []fired
}

// fired is a deadline the step was delivered: the timer it named, its due time and the runner time
// of the delivery.
type fired struct {
	ID  core.EffectID
	Due core.Time
	At  core.Time
}

type tallyEvent struct {
	Kind   string
	At     core.Time
	N      int64
	Ask    bool
	Timer  core.Time
	Fail   bool
	Effect core.EffectID
	Due    core.Time
}

type tallyEffect struct {
	ID    core.EffectID
	Kind  string
	Total int64
	Due   core.Time
	Fail  bool
	Ends  core.EffectID
}

func tallyStep(s tallyState, e tallyEvent) (tallyState, []tallyEffect) {
	s.Asked = slices.Clone(s.Asked)
	s.Fired = nil
	var out []tallyEffect
	emit := func(f tallyEffect) {
		s.Minted++
		f.ID = s.Minted
		out = append(out, f)
	}
	switch e.Kind {
	case "add":
		s.Total += e.N
		emit(tallyEffect{Kind: "answer", Total: s.Total})
		if e.Ask {
			emit(tallyEffect{Kind: "ask"})
			s.Asked = append(s.Asked, s.Minted)
		}
		if e.Fail {
			emit(tallyEffect{Kind: "ask", Fail: true})
			s.Asked = append(s.Asked, s.Minted)
		}
		if e.Timer != 0 {
			emit(tallyEffect{Kind: "timer", Due: e.Timer})
		}
	case "refuse":
		emit(tallyEffect{Kind: "answer", Total: -1})
	case "result":
		s.Asked = slices.DeleteFunc(s.Asked, func(id core.EffectID) bool { return id == e.Effect })
	case "withdraw":
		s.Asked = slices.DeleteFunc(s.Asked, func(id core.EffectID) bool { return id == e.Effect })
		emit(tallyEffect{Kind: "withdrawn", Ends: e.Effect})
	case "deadline":
		s.Fired = append(s.Fired, fired{ID: e.Effect, Due: e.Due, At: e.At})
	}
	return s, out
}

type tally struct{}

var _ corerun.Core[tallyState, tallyEvent, tallyEffect] = tally{}

func (tally) Name() string { return "tally" }

func (tally) At(e tallyEvent, at core.Time) (tallyEvent, core.Time) {
	source := e.At
	e.At = at
	return e, source
}

func (tally) Load(ctx context.Context, tx pgx.Tx, subject string, _ tallyEvent, kept corerun.Kept[tallyEffect]) (tallyState, error) {
	s := tallyState{Minted: kept.Minted}
	err := tx.QueryRow(ctx, `select total from corerun_tallies where subject = $1`, subject).Scan(&s.Total)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return tallyState{}, err
	}
	for _, f := range kept.Effects {
		if f.Kind == "ask" {
			s.Asked = append(s.Asked, f.ID)
		}
	}
	return s, nil
}

func (tally) Save(ctx context.Context, tx pgx.Tx, subject string, was, next tallyState) error {
	if next.Total != was.Total {
		if _, err := tx.Exec(ctx, `insert into corerun_tallies (subject, total) values ($1, $2)
			on conflict (subject) do update set total = excluded.total`, subject, next.Total); err != nil {
			return err
		}
	}
	for _, f := range next.Fired {
		if _, err := tx.Exec(ctx, `insert into corerun_fired (subject, id, due, at) values ($1, $2, $3, $4)`,
			subject, f.ID, f.Due, f.At); err != nil {
			return err
		}
	}
	return nil
}

func (tally) Minted(s tallyState) core.EffectID { return s.Minted }

func (tally) Spent(e tallyEvent, _, _ tallyState) bool { return e.Kind != "refuse" }

func (tally) Effect(f tallyEffect) corerun.Effect {
	view := corerun.Effect{ID: f.ID, Kind: f.Kind, Ends: f.Ends}
	switch f.Kind {
	case "ask":
		view.Carry, view.Keep = true, true
	case "timer":
		view.Keep, view.Due = true, f.Due
	}
	return view
}

func (tally) Names(e tallyEvent) core.EffectID {
	if e.Kind == "result" || e.Kind == "deadline" {
		return e.Effect
	}
	return 0
}

func (tally) Deliver(f tallyEffect) tallyEvent {
	return tallyEvent{Kind: "deadline", Effect: f.ID, Due: f.Due}
}

// errCarry is the failing write a fail ask plants after the step: its queue row is written first.
var errCarry = errors.New("the queue refused the ask after its row was written")

func (tally) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f tallyEffect) error {
	if _, err := tx.Exec(ctx, `insert into corerun_queue (subject, id, at) values ($1, $2, $3)`, subject, f.ID, at); err != nil {
		return err
	}
	if f.Fail {
		return errCarry
	}
	return nil
}

// tallyPool is a migrated database with the tally core's own tables.
func tallyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_corerun_test")
	if _, err := pool.Exec(t.Context(), `
		create table corerun_tallies (subject text primary key, total bigint not null);
		create table corerun_queue (subject text not null, id bigint not null, at bigint not null, primary key (subject, id));
		create table corerun_fired (subject text not null, id bigint not null, due bigint not null, at bigint not null)`); err != nil {
		t.Fatalf("create the tally core's tables: %v", err)
	}
	return pool
}

var epoch = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// ms is the runner time of t.
func ms(t time.Time) core.Time { return core.Time(t.UnixMilli()) }

func newTally(pool *pgxpool.Pool, c *clocktest.Fake) *corerun.Runner[tallyState, tallyEvent, tallyEffect] {
	return corerun.New(pool, tallyStep, corerun.Core[tallyState, tallyEvent, tallyEffect](tally{})).WithClock(c)
}

func apply(t *testing.T, r *corerun.Runner[tallyState, tallyEvent, tallyEffect], subject, key string, e tallyEvent) corerun.Result[tallyEffect] {
	t.Helper()
	result, err := r.Apply(t.Context(), subject, key, e)
	if err != nil {
		t.Fatalf("apply %s %s: %v", subject, key, err)
	}
	return result
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func total(t *testing.T, pool *pgxpool.Pool, subject string) int64 {
	t.Helper()
	var n int64
	err := pool.QueryRow(t.Context(), `select total from corerun_tallies where subject = $1`, subject).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the tally of %s: %v", subject, err)
	}
	return n
}

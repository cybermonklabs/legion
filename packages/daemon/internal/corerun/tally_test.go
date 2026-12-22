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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_corerun_test", func() int { return testwait.Run(m) }))
}

// The tally core is the smallest core that has every kind of effect the runner handles: an answer
// it neither carries nor keeps, and an ask it carries into a queue and keeps until its result names
// it or a withdrawal settles it. Its state is its own table, as a core's is. It shares no project
// state, asks for no points and holds no fact; the cores that embed it add each where a test needs
// it.

type tallyState struct {
	Total  int64
	Minted core.EffectID
	Asked  []core.EffectID
}

type tallyEvent struct {
	Kind   string
	At     core.Time
	N      int64
	Ask    bool
	Fail   bool
	Effect core.EffectID
}

type tallyEffect struct {
	ID    core.EffectID
	Kind  string
	Total int64
	Fail  bool
	Ends  core.EffectID
}

func tallyStep(s tallyState, e tallyEvent) (tallyState, []tallyEffect) {
	s.Asked = slices.Clone(s.Asked)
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
	case "refuse":
		emit(tallyEffect{Kind: "answer", Total: -1})
	case "result":
		s.Asked = slices.DeleteFunc(s.Asked, func(id core.EffectID) bool { return id == e.Effect })
	case "withdraw":
		s.Asked = slices.DeleteFunc(s.Asked, func(id core.EffectID) bool { return id == e.Effect })
		emit(tallyEffect{Kind: "withdrawn", Ends: e.Effect})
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

func (tally) LockComposition(context.Context, pgx.Tx, string) (core.Time, error) { return 0, nil }

func (tally) ComposedStep(_ context.Context, _ pgx.Tx, _ string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	next, effects := tallyStep(s, e)
	return next, effects, nil
}

func (tally) SaveAt(ctx context.Context, tx pgx.Tx, subject string, _ core.Time, was, next tallyState) error {
	if next.Total != was.Total {
		if _, err := tx.Exec(ctx, `insert into corerun_tallies (subject, total) values ($1, $2)
			on conflict (subject) do update set total = excluded.total`, subject, next.Total); err != nil {
			return err
		}
	}
	return nil
}

// errNoPoints is the tally core's answer to a point: it asks for none.
var errNoPoints = errors.New("the tally core asks for no points")

func (tally) PointEvent(context.Context, pgx.Tx, corerun.Point) (tallyEvent, bool, error) {
	return tallyEvent{}, false, errNoPoints
}

func (tally) OpenFact(ctx context.Context) context.Context { return ctx }

func (tally) SettleFact(context.Context, pgx.Tx) error { return nil }

func (tally) Minted(s tallyState) core.EffectID { return s.Minted }

func (tally) Spent(e tallyEvent, _, _ tallyState) bool { return e.Kind != "refuse" }

func (tally) Effect(f tallyEffect) corerun.Effect {
	view := corerun.Effect{ID: f.ID, Kind: f.Kind, Ends: f.Ends}
	switch f.Kind {
	case "ask":
		view.Carry, view.Keep = true, true
	}
	return view
}

func (tally) Names(e tallyEvent) core.EffectID {
	if e.Kind == "result" {
		return e.Effect
	}
	return 0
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

// tallyPool is a migrated database with the tally core's tables and issue trees for its test subjects.
func tallyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_corerun_test")
	if _, err := pool.Exec(t.Context(), `
		create table corerun_tallies (subject text primary key, total bigint not null);
		create table corerun_queue (subject text not null, id bigint not null, at bigint not null, primary key (subject, id))`); err != nil {
		t.Fatalf("create the tally core's tables: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select subject, $1::text || '-' || subject, $1, subject, 'implementing', 1, 'in_progress', 'U', 1
		from unnest(array['a', 'b', 's']) as subjects(subject)`, testpg.Project); err != nil {
		t.Fatalf("seed the tally subjects' issue trees: %v", err)
	}
	return pool
}

// factPool is pool as the daemon hands it out (testpg.ForProject): a runner on it waits in its fact
// gate and takes the barrier of its project, as the daemon's does.
func factPool(pool *pgxpool.Pool) corerun.Pool {
	return testpg.ForProject(pool).(corerun.Pool)
}

var epoch = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// ms is the runner time of t.
func ms(t time.Time) core.Time { return core.Time(t.UnixMilli()) }

func newTally(pool *pgxpool.Pool, c *clocktest.Fake) *corerun.Runner[tallyState, tallyEvent, tallyEffect] {
	return corerun.NewComposed[tallyState, tallyEvent, tallyEffect](factPool(pool), tally{}).WithClock(c)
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

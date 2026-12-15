package corerun_test

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
)

var errPointReader = errors.New("point reader failed")

type pointTally struct {
	tally
	fail core.EffectID
}

func (pointTally) ComposedStep(_ context.Context, _ pgx.Tx, _ string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	next, effects := tallyStep(s, e)
	return next, effects, nil
}

func (p pointTally) PointEvent(ctx context.Context, tx pgx.Tx, project, issue string, id core.EffectID, now core.Time) (tallyEvent, bool, error) {
	if id == p.fail {
		return tallyEvent{}, false, errPointReader
	}
	var due core.Time
	err := tx.QueryRow(ctx, `select due from core_obligation_points where core = 'tally' and project = $1 and issue = $2 and id = $3`, project, issue, id).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return tallyEvent{}, false, nil
	}
	return tallyEvent{Kind: "add", N: 1}, due <= now, err
}

func seedPoint(t *testing.T, pool *pgxpool.Pool, issue string, id int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into core_obligation_tables (core, project, state) values ('tally','P','{}') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into core_obligation_points
		(core,project,issue,generation,id,due,kind,subject,episode,point)
		values ('tally','P',$1,1,$2,$3,'step',$1 || '/a',1,'work')`, issue, id, epoch.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func TestComposedSweepConsumesADuePointOnce(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	seedPoint(t, pool, "s", 1)
	adapter := pointTally{}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter, adapter).WithClock(clocktest.New(epoch))
	if n, err := runner.Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("first Sweep = %d, %v, want 1, nil", n, err)
	}
	if got := total(t, pool, "s"); got != 1 {
		t.Fatalf("total = %d, want 1", got)
	}
	if n, err := runner.Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("second Sweep = %d, %v, want 0, nil", n, err)
	}
	if n := count(t, pool, `select count(*) from core_obligation_points`); n != 0 {
		t.Fatalf("remaining due points = %d, want 0", n)
	}
}

func TestComposedSweepReportsCommittedPointsBeforeFailure(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	seedPoint(t, pool, "s", 1)
	seedPoint(t, pool, "s", 2)
	adapter := pointTally{fail: 2}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter, adapter).WithClock(clocktest.New(epoch))
	if n, err := runner.Sweep(t.Context()); n != 1 || !errors.Is(err, errPointReader) {
		t.Fatalf("Sweep = %d, %v, want 1 and the point-reader error", n, err)
	}
	if n := count(t, pool, `select count(*) from core_obligation_points`); n != 1 {
		t.Fatalf("remaining due points = %d, want the failed point", n)
	}
	if got := total(t, pool, "s"); got != 1 {
		t.Fatalf("committed total = %d, want 1", got)
	}
}

// A runner Owning some subjects sweeps what is due of them and nothing of the others, a kept
// deadline and an obligation point alike, and answers only them as its Subjects: every project's
// daemon on a database shares the runner's tables, and what is due of another project's issue waits
// for that project's daemon.
func TestAnOwningRunnerSweepsAndAnswersOnlyItsOwnSubjects(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	adapter := pointTally{}
	owning := func(own string) *corerun.Runner[tallyState, tallyEvent, tallyEffect] {
		return corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter, adapter).WithClock(c).
			Owning(func(subject string) bool { return subject == own })
	}
	ofS, ofT := owning("s"), owning("t")
	apply(t, ofS, "s", "timer", tallyEvent{Kind: "add", N: 1, Timer: ms(epoch.Add(10 * time.Second))})
	apply(t, ofS, "t", "timer", tallyEvent{Kind: "add", N: 1, Timer: ms(epoch.Add(10 * time.Second))})
	seedPoint(t, pool, "s", 1)
	seedPoint(t, pool, "t", 2)
	c.Advance(time.Minute)

	if subjects, err := ofS.Subjects(t.Context()); err != nil || !reflect.DeepEqual(subjects, []string{"s"}) {
		t.Fatalf("the subjects of the runner owning s = %q, %v; want [s]", subjects, err)
	}
	if n, err := ofS.Sweep(t.Context()); err != nil || n != 2 {
		t.Fatalf("the sweep of the runner owning s delivered %d, %v; want its deadline and its point, 2", n, err)
	}
	if n := count(t, pool, `select count(*) from core_effects where kind = 'timer' and subject = 't'`); n != 1 {
		t.Fatalf("kept timers of t after the sweep of s = %d, want t's own, 1", n)
	}
	if n := count(t, pool, `select count(*) from core_obligation_points where issue = 't'`); n != 1 {
		t.Fatalf("points of t after the sweep of s = %d, want t's own, 1", n)
	}
	if n, err := ofT.Sweep(t.Context()); err != nil || n != 2 {
		t.Fatalf("the sweep of the runner owning t delivered %d, %v; want its deadline and its point, 2", n, err)
	}
	if n := count(t, pool, `select count(*) from core_effects where kind = 'timer'`) + count(t, pool, `select count(*) from core_obligation_points`); n != 0 {
		t.Fatalf("timers and points left after both sweeps = %d, want none", n)
	}
}

// An apply that keeps a deadline earlier than the runner's next due time moves NextDue to it, and
// OnApplied is called once each apply commits, so the daemon's timer is re-armed for it. A point
// already due answers a due time not after now. The control, in the same run: an earlier deadline of
// a subject the runner does not own leaves NextDue where it was.
func TestNextDueMovesToAnEarlierDeadlineAnApplyKeeps(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	adapter := pointTally{}
	var applied atomic.Int32
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter, adapter).WithClock(c).
		Owning(func(subject string) bool { return subject != "other" }).OnApplied(func() { applied.Add(1) })
	next := func() (time.Duration, bool) {
		t.Helper()
		d, ok, err := runner.NextDue(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return d, ok
	}
	if d, ok := next(); ok {
		t.Fatalf("NextDue with nothing kept = %s, want none", d)
	}
	apply(t, runner, "s", "later", tallyEvent{Kind: "add", N: 1, Timer: ms(epoch.Add(time.Hour))})
	if d, ok := next(); !ok || d != time.Hour || applied.Load() != 1 {
		t.Fatalf("after keeping a deadline an hour out, NextDue = %s, %v with %d applies told; want 1h, true, 1", d, ok, applied.Load())
	}
	apply(t, runner, "other", "sooner", tallyEvent{Kind: "add", N: 1, Timer: ms(epoch.Add(time.Minute))})
	if d, _ := next(); d != time.Hour {
		t.Fatalf("after another subject's earlier deadline, NextDue = %s, want the hour of its own", d)
	}
	apply(t, runner, "s", "sooner", tallyEvent{Kind: "add", N: 1, Timer: ms(epoch.Add(10 * time.Second))})
	if d, ok := next(); !ok || d != 10*time.Second || applied.Load() != 3 {
		t.Fatalf("after keeping a deadline ten seconds out, NextDue = %s, %v with %d applies told; want 10s, true, 3", d, ok, applied.Load())
	}
	seedPoint(t, pool, "s", 1)
	if d, ok := next(); !ok || d > 0 {
		t.Fatalf("with a point due now, NextDue = %s, %v; want at most zero, true", d, ok)
	}
}

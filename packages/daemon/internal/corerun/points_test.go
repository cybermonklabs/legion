package corerun_test

import (
	"context"
	"errors"
	"testing"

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

func seedPoint(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into core_obligation_tables (core, project, state) values ('tally','P','{}') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into core_obligation_points
		(core,project,issue,generation,id,due,kind,subject,episode,point)
		values ('tally','P','s',1,$1,$2,'step','s/a',1,'work')`, id, epoch.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func TestComposedSweepConsumesADuePointOnce(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	seedPoint(t, pool, 1)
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
	seedPoint(t, pool, 1)
	seedPoint(t, pool, 2)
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

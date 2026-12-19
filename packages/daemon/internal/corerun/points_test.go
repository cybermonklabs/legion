package corerun_test

import (
	"context"
	"errors"
	"fmt"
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

// PointEvent answers a point due while its obligation is open in the tally core's own table
// (corerun_open, openObligation), and fails a point whose id is p.fail.
func (p pointTally) PointEvent(ctx context.Context, tx pgx.Tx, point corerun.Point) (tallyEvent, bool, error) {
	if point.ID == p.fail {
		return tallyEvent{}, false, errPointReader
	}
	var open bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from corerun_open where subject = $1)`, point.Subject).Scan(&open); err != nil || !open {
		return tallyEvent{}, false, err
	}
	return tallyEvent{Kind: "add", N: 1}, true, nil
}

// pointPool is tallyPool with the table of the tally core's open obligations.
func pointPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := tallyPool(t)
	if _, err := pool.Exec(t.Context(), `create table corerun_open (subject text primary key)`); err != nil {
		t.Fatalf("create the tally core's table of open obligations: %v", err)
	}
	return pool
}

// tallyPoint is point id of issue: the work point, due at the epoch, of the obligation issue/a.
func tallyPoint(issue string, id core.EffectID) corerun.Point {
	return corerun.Point{Project: "P", Issue: issue, ID: id, Due: ms(epoch), Kind: "step", Subject: issue + "/a", Episode: 1, Point: "work"}
}

// openObligation opens the obligation of p in the tally core's own table.
func openObligation(t *testing.T, pool *pgxpool.Pool, p corerun.Point) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into corerun_open (subject) values ($1) on conflict do nothing`, p.Subject); err != nil {
		t.Fatal(err)
	}
}

// spent is how many times the key of p is spent (core_events): the key names p's obligation and
// which of its points p is, point:<project>:<kind>:<episode>:<point>:<subject>.
func spent(t *testing.T, pool *pgxpool.Pool, p corerun.Point) int {
	t.Helper()
	return count(t, pool, `select count(*) from core_events where core = 'tally' and subject = $1 and key = $2`,
		p.Issue, fmt.Sprintf("point:%s:%s:%d:%s:%s", p.Project, p.Kind, p.Episode, p.Point, p.Subject))
}

func pointRunner(pool *pgxpool.Pool, adapter pointTally, c *clocktest.Fake) *corerun.Runner[tallyState, tallyEvent, tallyEffect] {
	return corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter, adapter).WithClock(c)
}

// DeliverPoint applies a point once, as the outbox's core-point lane hands it the row that carries
// it: the point's event applies under the key point:<project>:<kind>:<episode>:<point>:<subject>,
// and the same point handed again, as a second run of the row after a lease that lapsed mid-apply
// hands it, applies nothing and answers false.
func TestDeliverPointAppliesAPointOnce(t *testing.T) {
	t.Parallel()
	pool := pointPool(t)
	p := tallyPoint("s", 1)
	openObligation(t, pool, p)
	runner := pointRunner(pool, pointTally{}, clocktest.New(epoch))
	if delivered, err := runner.DeliverPoint(t.Context(), p); err != nil || !delivered {
		t.Fatalf("the first DeliverPoint = %v, %v; want true, nil", delivered, err)
	}
	if delivered, err := runner.DeliverPoint(t.Context(), p); err != nil || delivered {
		t.Fatalf("the second DeliverPoint = %v, %v; want false, nil: the key is spent", delivered, err)
	}
	if got, keys := total(t, pool, "s"), spent(t, pool, p); got != 1 || keys != 1 {
		t.Fatalf("after the point twice the total is %d and its key is spent %d times; want 1 and 1", got, keys)
	}
}

// A point's key names its obligation and which of its points it is, not the id of the effect that
// asked it, which a core mints in each subject's table and so may mint again for another
// obligation: the work points of two obligations asked under one id each apply, and the work point
// of the first again under another id applies nothing. A key of the effect's id answers the second
// obligation's point as the first's repeat, and fires nothing.
func TestDeliverPointKeysAPointByItsObligationAndPoint(t *testing.T) {
	t.Parallel()
	pool := pointPool(t)
	first := tallyPoint("s", 1)
	second := first
	second.Subject = "s/b"
	again := first
	again.ID = 7
	openObligation(t, pool, first)
	openObligation(t, pool, second)
	runner := pointRunner(pool, pointTally{}, clocktest.New(epoch))
	for _, p := range []corerun.Point{first, second} {
		if delivered, err := runner.DeliverPoint(t.Context(), p); err != nil || !delivered {
			t.Fatalf("DeliverPoint of the work point of %s, asked as effect %d = %v, %v; want true, nil", p.Subject, p.ID, delivered, err)
		}
	}
	if delivered, err := runner.DeliverPoint(t.Context(), again); err != nil || delivered {
		t.Fatalf("DeliverPoint of the work point of %s again, asked as effect %d = %v, %v; want false, nil: its key is spent",
			again.Subject, again.ID, delivered, err)
	}
	if got, keys := total(t, pool, "s"), spent(t, pool, first)+spent(t, pool, second); got != 2 || keys != 2 {
		t.Fatalf("after the two obligations' work points and the first's again the total is %d and their keys are spent %d times; want 2 and 2",
			got, keys)
	}
}

// A point the runner's time has not reached is refused (corerun.ErrPointNotYetDue) and changes
// nothing, so its row runs again on the outbox's backoff and is never finished undelivered; at its
// time it applies.
func TestDeliverPointRefusesAPointBeforeItsTime(t *testing.T) {
	t.Parallel()
	pool := pointPool(t)
	p := tallyPoint("s", 1)
	openObligation(t, pool, p)
	c := clocktest.New(epoch.Add(-time.Millisecond))
	runner := pointRunner(pool, pointTally{}, c)
	if delivered, err := runner.DeliverPoint(t.Context(), p); !errors.Is(err, corerun.ErrPointNotYetDue) || delivered {
		t.Fatalf("DeliverPoint a millisecond before the point = %v, %v; want false and ErrPointNotYetDue", delivered, err)
	}
	if got, keys := total(t, pool, "s"), spent(t, pool, p); got != 0 || keys != 0 {
		t.Fatalf("after the refusal the total is %d and the key is spent %d times; want nothing applied", got, keys)
	}
	c.Advance(time.Millisecond)
	if delivered, err := runner.DeliverPoint(t.Context(), p); err != nil || !delivered {
		t.Fatalf("DeliverPoint at the point = %v, %v; want true, nil", delivered, err)
	}
}

// A point whose obligation has ended, which the core answers not due, applies nothing and answers
// false with no error, so the row that carries it finishes with nothing done.
func TestDeliverPointOfAnEndedObligationAppliesNothing(t *testing.T) {
	t.Parallel()
	pool := pointPool(t)
	p := tallyPoint("s", 1)
	runner := pointRunner(pool, pointTally{}, clocktest.New(epoch))
	if delivered, err := runner.DeliverPoint(t.Context(), p); err != nil || delivered {
		t.Fatalf("DeliverPoint of an ended obligation's point = %v, %v; want false, nil", delivered, err)
	}
	if got, keys := total(t, pool, "s"), spent(t, pool, p); got != 0 || keys != 0 {
		t.Fatalf("the ended obligation's point left the total %d and its key spent %d times; want nothing applied", got, keys)
	}
}

// Each point is delivered in a transaction of its own: a point whose delivery fails, after an
// earlier point of the same issue committed, leaves that one done and itself undelivered.
func TestAFailedPointLeavesAnEarlierCommittedPointDone(t *testing.T) {
	t.Parallel()
	pool := pointPool(t)
	first, failing := tallyPoint("s", 1), tallyPoint("s", 2)
	failing.Point = "alert"
	openObligation(t, pool, first)
	runner := pointRunner(pool, pointTally{fail: failing.ID}, clocktest.New(epoch))
	if delivered, err := runner.DeliverPoint(t.Context(), first); err != nil || !delivered {
		t.Fatalf("DeliverPoint of the first point = %v, %v; want true, nil", delivered, err)
	}
	if delivered, err := runner.DeliverPoint(t.Context(), failing); !errors.Is(err, errPointReader) || delivered {
		t.Fatalf("DeliverPoint of the failing point = %v, %v; want false and the point reader's error", delivered, err)
	}
	if got, done, undone := total(t, pool, "s"), spent(t, pool, first), spent(t, pool, failing); got != 1 || done != 1 || undone != 0 {
		t.Fatalf("the total is %d and the keys of the first and the failing point are spent %d and %d times; want 1, 1 and 0", got, done, undone)
	}
}

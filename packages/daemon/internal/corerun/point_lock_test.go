package corerun_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// endingTally is pointTally whose end event ends the obligation ends in the apply's transaction, as
// a composed step that closes an obligation drops it from the project's table, and then holds that
// transaction open, and with it the runner's locks, until commit closes. It calls ended once the
// obligation is gone in the transaction.
type endingTally struct {
	pointTally
	ends   string
	ended  func()
	commit <-chan struct{}
}

func (c endingTally) ComposedStep(ctx context.Context, tx pgx.Tx, subject string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	if e.Kind != "end" {
		return c.pointTally.ComposedStep(ctx, tx, subject, s, e)
	}
	if _, err := tx.Exec(ctx, `delete from corerun_open where subject = $1`, c.ends); err != nil {
		return s, nil, err
	}
	c.ended()
	select {
	case <-c.commit:
		return s, nil, nil
	case <-ctx.Done():
		return s, nil, ctx.Err()
	}
}

// lockingTally is pointTally that calls locking when the runner starts to take its locks: the
// composition's lock (Core.LockComposition) is the first of them.
type lockingTally struct {
	pointTally
	locking func()
}

func (c lockingTally) LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error) {
	c.locking()
	return c.pointTally.LockComposition(ctx, tx, subject)
}

// A point whose obligation an apply of its issue ends while the point's delivery waits on the
// runner's locks is not delivered: the delivery reads the obligation (Core.PointEvent) only once it
// holds the locks, so after the apply that held them committed. The apply ends the obligation and
// holds its transaction open; the delivery then starts and reaches the runner's locks; only then
// does the apply commit. Each runs on a pool of its own (store.NewPool), as two daemons' runners
// do, so no fact turn orders the two and only the runner's locks do.
//
// The fault it catches is a delivery that reads the obligation before it holds the locks (its
// control: Core.PointEvent moved ahead of the runner's lock in DeliverPoint, which reads the
// obligation still open, waits on the lock for the apply's commit, and delivers the point anyway).
func TestAPointWhoseObligationAnApplyEndsWhileItsDeliveryWaitsOnTheLockIsNotDelivered(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := pointPool(t)
	p := tallyPoint("s", 1)
	openObligation(t, pool, p)

	ended, locking, commit := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ender := endingTally{ends: p.Subject, ended: sync.OnceFunc(func() { close(ended) }), commit: commit}
	deliverer := lockingTally{locking: sync.OnceFunc(func() { close(locking) })}
	ending := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), ender).WithClock(clocktest.New(epoch))
	delivering := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), deliverer).WithClock(clocktest.New(epoch))

	applied := make(chan error, 1)
	go func() {
		_, err := ending.Apply(ctx, p.Issue, "end", tallyEvent{Kind: "end"})
		applied <- err
	}()
	select {
	case <-ended:
	case err := <-applied:
		t.Fatalf("the apply answered %v before it ended the obligation", err)
	case <-ctx.Done():
		t.Fatal("the apply did not end the obligation within a minute")
	}

	type delivery struct {
		delivered bool
		err       error
	}
	delivered := make(chan delivery, 1)
	go func() {
		d, err := delivering.DeliverPoint(ctx, p)
		delivered <- delivery{d, err}
	}()
	select {
	case <-locking:
	case d := <-delivered:
		t.Fatalf("DeliverPoint answered %v, %v before it took the runner's locks", d.delivered, d.err)
	case <-ctx.Done():
		t.Fatal("DeliverPoint did not reach the runner's locks within a minute")
	}

	close(commit)
	if err := <-applied; err != nil {
		t.Fatalf("the apply that ends the obligation: %v", err)
	}
	if d := <-delivered; d.err != nil || d.delivered {
		t.Fatalf("DeliverPoint of the point whose obligation the apply ended = %v, %v; want false, nil", d.delivered, d.err)
	}
	if got, keys := total(t, pool, "s"), spent(t, pool, p); got != 0 || keys != 0 {
		t.Fatalf("the point whose obligation the apply ended left the total %d and its key spent %d times; want nothing applied", got, keys)
	}
}

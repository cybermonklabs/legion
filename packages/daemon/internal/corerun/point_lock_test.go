package corerun_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// endingTally removes an obligation and keeps the transaction open until the test releases it.
type endingTally struct {
	pointTally
	ends   string
	ended  chan<- int32
	commit <-chan struct{}
}

func (c endingTally) ComposedStep(ctx context.Context, tx pgx.Tx, subject string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	if e.Kind != "end" {
		return c.pointTally.ComposedStep(ctx, tx, subject, s, e)
	}
	if _, err := tx.Exec(ctx, `delete from corerun_open where subject = $1`, c.ends); err != nil {
		return s, nil, err
	}
	c.ended <- int32(tx.Conn().PgConn().PID())
	select {
	case <-c.commit:
		return s, nil, nil
	case <-ctx.Done():
		return s, nil, ctx.Err()
	}
}

type pointWaitPool struct {
	*store.Pool
	began chan<- int32
}

func (p pointWaitPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	if err == nil {
		p.began <- int32(tx.Conn().PgConn().PID())
	}
	return tx, err
}

// Delivery must not read the obligation until the apply that ends it commits. The usual path
// waits at the barrier. A holder without the barrier forces delivery to wait at the subject
// row as well, so moving PointEvent ahead of the row lock would still fail this test.
func TestAPointWhoseObligationAnApplyEndsWhileItsDeliveryWaitsOnTheLockIsNotDelivered(t *testing.T) {
	t.Parallel()
	t.Run("project barrier", func(t *testing.T) {
		t.Parallel()
		testPointDeliveryAfterEnd(t, true)
	})
	t.Run("subject row", func(t *testing.T) {
		t.Parallel()
		testPointDeliveryAfterEnd(t, false)
	})
}

func testPointDeliveryAfterEnd(t *testing.T, holdBarrier bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pool := pointPool(t)
	p := tallyPoint("s", 1)
	openObligation(t, pool, p)

	ended, began, commit := make(chan int32, 1), make(chan int32, 1), make(chan struct{})
	endPool, deliverPool := store.NewPool(pool), store.NewPool(pool)
	endPool.UseProject(p.Project)
	deliverPool.UseProject(p.Project)
	ender := endingTally{ends: p.Subject, ended: ended, commit: commit}
	ending := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](endPool, ender).WithClock(clocktest.New(epoch))
	delivering := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pointWaitPool{deliverPool, began}, pointTally{}).WithClock(clocktest.New(epoch))

	applied := make(chan error, 1)
	go func() {
		event := tallyEvent{Kind: "end"}
		if holdBarrier {
			_, err := ending.Apply(ctx, p.Issue, "end", event)
			applied <- err
			return
		}
		applied <- testpg.TransactUnserialized(ctx, endPool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := ending.ApplyIn(ctx, tx, p.Issue, "end", event)
			return err
		})
	}()
	var holder int32
	select {
	case holder = <-ended:
	case err := <-applied:
		t.Fatalf("the apply answered %v before it ended the obligation", err)
	case <-ctx.Done():
		t.Fatal("the apply did not end the obligation")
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
	waiter := testwait.Receive(t, "the point delivery's transaction", began)
	testwait.Until(t, "the point delivery to wait behind the apply", func() (bool, bool) {
		select {
		case d := <-delivered:
			t.Fatalf("DeliverPoint answered %v, %v before it waited for the apply", d.delivered, d.err)
		default:
		}
		var blocked bool
		if err := pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1))`, waiter, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})

	close(commit)
	if err := testwait.Receive(t, "the apply to commit", applied); err != nil {
		t.Fatalf("the apply that ends the obligation: %v", err)
	}
	if d := testwait.Receive(t, "the point delivery to finish", delivered); d.err != nil || d.delivered {
		t.Fatalf("DeliverPoint of the point whose obligation the apply ended = %v, %v; want false, nil", d.delivered, d.err)
	}
	if got, keys := total(t, pool, "s"), spent(t, pool, p); got != 0 || keys != 0 {
		t.Fatalf("the point whose obligation the apply ended left the total %d and its key spent %d times; want nothing applied", got, keys)
	}
}

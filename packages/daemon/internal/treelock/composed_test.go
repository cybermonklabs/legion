package treelock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A transaction counts in the minute's ComposedPeak from its Compose until it ends, committed or
// rolled back (the store's transaction layer ends its held record), and once however many applies
// it composes: two transactions open at once that compose read 2, and with neither left the next
// minute reads 0. The control is a transaction that never composes, which reads 0 while it is open.
// No other test of this package composes or reads the minute, which is the process's own.
func TestAComposedTransactionCountsOnceUntilItEnds(t *testing.T) {
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	at := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	treelock.Minute(at)

	open := func(compose bool, end error) (composed <-chan struct{}, release chan<- struct{}, done <-chan error) {
		reached, let, answered := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			answered <- store.Transact(ctx, pool, func(ctx context.Context, _ pgx.Tx) error {
				if compose {
					treelock.HeldOf(ctx).Compose()
					treelock.HeldOf(ctx).Compose()
				}
				close(reached)
				<-let
				return end
			})
		}()
		return reached, let, answered
	}

	reached, release, done := open(false, nil)
	<-reached
	if got := treelock.Minute(at).ComposedPeak; got != 0 {
		t.Fatalf("with a transaction open that composes nothing the minute reads %d composed; want 0", got)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	rollBack := errors.New("roll back")
	firstReached, firstRelease, firstDone := open(true, nil)
	secondReached, secondRelease, secondDone := open(true, rollBack)
	<-firstReached
	<-secondReached
	if got := treelock.Minute(at).ComposedPeak; got != 2 {
		t.Fatalf("with two transactions open that each composed twice the minute reads %d composed; want 2", got)
	}
	close(firstRelease)
	close(secondRelease)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; !errors.Is(err, rollBack) {
		t.Fatalf("the second transaction answered %v; want its rollback", err)
	}
	if got := treelock.Minute(at).ComposedPeak; got != 2 {
		t.Fatalf("the minute both transactions ended in reads %d composed; want the 2 it started with", got)
	}
	if got := treelock.Minute(at).ComposedPeak; got != 0 {
		t.Fatalf("the minute after both ended reads %d composed; want 0", got)
	}
}

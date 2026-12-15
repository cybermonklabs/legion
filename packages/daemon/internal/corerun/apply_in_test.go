package corerun_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ApplyIn applies in the transaction its caller holds open, under the subject lock Apply takes:
// two applies of one subject in that one transaction mint their ids in order and each sees the
// other's write, and an apply of the same subject in a second transaction waits for the first
// transaction to commit and then sees its writes, as two Applies of one subject do. A ctx that
// carries no open transaction applies nothing.
func TestApplyInAppliesInTheCallersTransactionUnderTheSubjectLock(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	runner := newTally(pool, clocktest.New(epoch))
	ctx := t.Context()
	if _, err := runner.ApplyIn(ctx, nil, "s", "outside", tallyEvent{Kind: "add", N: 1}); err == nil {
		t.Fatal("ApplyIn outside a transaction's scope applied, want it refused")
	}
	if n := count(t, pool, `select count(*) from core_subjects`); n != 0 {
		t.Fatalf("subjects after the refused ApplyIn = %d, want 0", n)
	}

	held, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			one, err := runner.ApplyIn(ctx, tx, "s", "one", tallyEvent{Kind: "add", N: 2})
			if err != nil {
				return err
			}
			two, err := runner.ApplyIn(ctx, tx, "s", "two", tallyEvent{Kind: "add", N: 3})
			if err != nil {
				return err
			}
			if one.Effects[0].ID != 1 || one.Effects[0].Total != 2 || two.Effects[0].ID != 2 || two.Effects[0].Total != 5 {
				t.Errorf("two applies in one transaction answered %+v and %+v, want ids 1 and 2 with totals 2 and 5", one.Effects, two.Effects)
			}
			close(held)
			<-release
			return nil
		})
	}()
	<-held

	type answer struct {
		result corerun.Result[tallyEffect]
		err    error
	}
	second := make(chan answer, 1)
	go func() {
		var got answer
		got.err = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got.result, err = runner.ApplyIn(ctx, tx, "s", "three", tallyEvent{Kind: "add", N: 4})
			return err
		})
		second <- got
	}()
	select {
	case got := <-second:
		t.Fatalf("the second transaction applied %+v (%v) while the first held the subject's lock, want it to wait", got.result, got.err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first transaction: %v", err)
	}
	got := <-second
	if got.err != nil {
		t.Fatalf("second transaction: %v", got.err)
	}
	if len(got.result.Effects) != 1 || got.result.Effects[0].ID != 3 || got.result.Effects[0].Total != 9 {
		t.Fatalf("the waiting apply answered %+v, want id 3 and total 9 over the first transaction's writes", got.result.Effects)
	}
	if got := total(t, pool, "s"); got != 9 {
		t.Fatalf("committed total = %d, want 9", got)
	}
}

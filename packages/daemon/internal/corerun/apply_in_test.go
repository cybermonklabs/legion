package corerun_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	facts := factPool(pool)
	first := make(chan error, 1)
	go func() {
		first <- store.TransactScoped(ctx, facts, "apply two events", treelock.ForIssues("s"), func(ctx context.Context, tx pgx.Tx) error {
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
	select {
	case <-held:
	case err := <-first:
		t.Fatalf("the first transaction answered before applying both events: %v", err)
	}

	type answer struct {
		result corerun.Result[tallyEffect]
		err    error
	}
	second := make(chan answer, 1)
	go func() {
		var got answer
		got.err = store.TransactScoped(ctx, facts, "apply one event", treelock.ForIssues("s"), func(ctx context.Context, tx pgx.Tx) error {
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

// nestingTally is the tally core whose carrier of its first ask applies a second ask to the same
// subject in the carrier's own transaction (ApplyIn), as the workflow engine's start, inside the
// carrier of a start the workflow core owed, applies the settle before that start.
type nestingTally struct {
	tally
	runner *corerun.Runner[tallyState, tallyEvent, tallyEffect]
	nested bool
}

func (c *nestingTally) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f tallyEffect) error {
	if err := c.tally.Carry(ctx, tx, subject, at, f); err != nil || c.nested {
		return err
	}
	c.nested = true
	_, err := c.runner.ApplyIn(ctx, tx, subject, "inner", tallyEvent{Kind: "add", N: 3, Ask: true})
	return err
}

// A carrier's apply to its own subject in the same transaction mints after the outer apply's ids:
// the outer add mints its answer and its ask at ids 1 and 2, the inner one, applied by the ask's
// carrier, at 3 and 4, and the subject's minted id after both is 4. An inner apply that read the
// subject's minted id from before the outer apply would mint its ask at 2 again, which the queue
// refuses.
func TestACarriersApplyToItsOwnSubjectMintsAfterTheOuterApply(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	adapter := &nestingTally{}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](factPool(pool), adapter).WithClock(clocktest.New(epoch))
	adapter.runner = runner
	outer := apply(t, runner, "s", "outer", tallyEvent{Kind: "add", N: 2, Ask: true})
	if len(outer.Effects) != 2 || outer.Effects[0].ID != 1 || outer.Effects[1].ID != 2 {
		t.Fatalf("the outer apply answered %+v, want its answer and ask at ids 1 and 2", outer.Effects)
	}
	if n := count(t, pool, `select count(*) from corerun_queue where subject = 's' and id in (2, 4)`); n != 2 {
		t.Fatalf("queued asks under ids 2 and 4 = %d, want both", n)
	}
	if n := count(t, pool, `select count(*) from core_subjects where subject = 's' and minted = 4`); n != 1 {
		t.Fatal("the subject's minted id after both applies is not 4")
	}
	if got := total(t, pool, "s"); got != 5 {
		t.Fatalf("committed total = %d, want 5", got)
	}
}

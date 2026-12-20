package corerun_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type nestedFactKey struct{}
type nestedFact struct{ applied bool }

type reentrantTally struct {
	tally
	runner      *corerun.Runner[tallyState, tallyEvent, tallyEffect]
	afterNested error
}

func (*reentrantTally) OpenFact(ctx context.Context) context.Context {
	if _, ok := ctx.Value(nestedFactKey{}).(*nestedFact); ok {
		return ctx
	}
	return context.WithValue(ctx, nestedFactKey{}, &nestedFact{})
}

func (c *reentrantTally) SettleFact(ctx context.Context, _ pgx.Tx) error {
	fact := ctx.Value(nestedFactKey{}).(*nestedFact)
	if fact.applied {
		return nil
	}
	fact.applied = true
	_, err := c.runner.Apply(ctx, "s", "nested", tallyEvent{Kind: "add", N: 7})
	if err != nil {
		return err
	}
	return c.afterNested
}

// A fact's settle may synchronously apply a run-end event to the same issue.
// Bookkeeping after settle would let that event mint the outer effect ID again
// and then overwrite its newer state.
func TestSameIssueReentrySeesTheOuterApplyBeforeSettle(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	adapter := &reentrantTally{}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), adapter).WithClock(clocktest.New(epoch))
	adapter.runner = runner
	outer := apply(t, runner, "s", "outer", tallyEvent{Kind: "add", N: 5})
	if len(outer.Effects) != 1 || outer.Effects[0].ID != 1 {
		t.Fatalf("outer effects = %+v, want effect 1", outer.Effects)
	}
	replayed := apply(t, runner, "s", "nested", tallyEvent{Kind: "add", N: 7})
	if !replayed.Repeat || len(replayed.Effects) != 1 || replayed.Effects[0].ID != 2 || replayed.Effects[0].Total != 12 {
		t.Fatalf("nested replay = %+v, want the first nested result at effect 2 and total 12", replayed)
	}
	if got := total(t, pool, "s"); got != 12 {
		t.Fatalf("committed total = %d, want 12", got)
	}
	third := apply(t, runner, "s", "after", tallyEvent{Kind: "add", N: 1})
	if len(third.Effects) != 1 || third.Effects[0].ID != 3 {
		t.Fatalf("next effects = %+v, want effect 3", third.Effects)
	}
}

// Moving bookkeeping before settle must not commit it early: if the fact
// fails after a nested apply, both events and both state writes roll back.
func TestFailedSettleRollsBackNestedAndOuterApplies(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	failure := errors.New("settle failed after the nested apply")
	adapter := &reentrantTally{afterNested: failure}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), adapter).WithClock(clocktest.New(epoch))
	adapter.runner = runner
	if _, err := runner.Apply(t.Context(), "s", "outer", tallyEvent{Kind: "add", N: 5}); !errors.Is(err, failure) {
		t.Fatalf("outer apply returned %v, want the settle failure", err)
	}
	for label, query := range map[string]string{
		"tally":    `select count(*) from corerun_tallies`,
		"subjects": `select count(*) from core_subjects`,
		"events":   `select count(*) from core_events`,
	} {
		if n := count(t, pool, query); n != 0 {
			t.Errorf("%s after rollback = %d, want 0", label, n)
		}
	}
}

package corerun_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/corerun"
)

// The presence of a composed-step method on an adapter must not replace the
// step explicitly supplied to New. NewComposed chooses that method separately.
type compositionAwareTally struct{ tally }

func (compositionAwareTally) ComposedStep(_ context.Context, _ pgx.Tx, _ string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	e.N = 100
	next, effects := tallyStep(s, e)
	return next, effects, nil
}

type selectedComposition struct{}

func (selectedComposition) ComposedStep(_ context.Context, _ pgx.Tx, _ string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	e.N = 200
	next, effects := tallyStep(s, e)
	return next, effects, nil
}

func TestTheConstructorExplicitlyChoosesTheStep(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	adapter := compositionAwareTally{}
	ordinary := corerun.New(pool, tallyStep, adapter).WithClock(clocktest.New(epoch))
	if got := apply(t, ordinary, "ordinary", "add", tallyEvent{Kind: "add", N: 5}); len(got.Effects) != 1 || got.Effects[0].Total != 5 {
		t.Fatalf("New applied %+v, want the supplied step's total 5", got)
	}
	composed := corerun.NewComposed(pool, adapter, selectedComposition{}).WithClock(clocktest.New(epoch))
	if got := apply(t, composed, "composed", "add", tallyEvent{Kind: "add", N: 5}); len(got.Effects) != 1 || got.Effects[0].Total != 200 {
		t.Fatalf("NewComposed applied %+v, want the explicitly chosen composed step's total 200", got)
	}
}

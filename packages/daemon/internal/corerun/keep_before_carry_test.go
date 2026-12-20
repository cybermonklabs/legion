package corerun_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// keptAtCarry is the tally core whose step keeps a second ask beside the first (twoAsks) and whose
// carrier reads, as it carries each effect, the ids the runner keeps for the subject at that
// moment: what an apply of the same subject in the transaction, which a carrier may make
// (ApplyIn), would load as kept.
type keptAtCarry struct {
	tally
	seen map[core.EffectID][]core.EffectID
}

func (*keptAtCarry) ComposedStep(_ context.Context, _ pgx.Tx, _ string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	next, effects := twoAsks(s, e)
	return next, effects, nil
}

func (c *keptAtCarry) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f tallyEffect) error {
	rows, err := tx.Query(ctx, `select id from core_effects where core = $1 and subject = $2 order by id`, c.Name(), subject)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		c.seen[f.ID] = append(c.seen[f.ID], core.EffectID(id))
	}
	return c.tally.Carry(ctx, tx, subject, at, f)
}

// twoAsks is the tally step with a second ask kept in the same apply as the first.
func twoAsks(s tallyState, e tallyEvent) (tallyState, []tallyEffect) {
	s, out := tallyStep(s, e)
	if e.Kind == "add" && e.Ask {
		s.Minted++
		out = append(out, tallyEffect{ID: s.Minted, Kind: "ask"})
		s.Asked = append(s.Asked, s.Minted)
	}
	return s, out
}

// The runner keeps every kept effect of an apply before it carries the first one, so a carrier,
// and an apply of the same subject it makes in the transaction, reads the kept effects of the whole
// step beside the state the step saved: the first ask's carrier sees the second ask kept too. The
// workflow core needs this: its step saves each obligation it opens before any carrier runs, and a
// carrier's apply that finds an obligation with no kept detail fails (workflowcore's owedOn).
func TestACarrierSeesEveryEffectItsApplyKeeps(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := &keptAtCarry{seen: map[core.EffectID][]core.EffectID{}}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), c).WithClock(clocktest.New(epoch))
	result := apply(t, runner, "s", "two-asks", tallyEvent{Kind: "add", N: 1, Ask: true})
	var asks []core.EffectID
	for _, f := range result.Effects {
		if f.Kind == "ask" {
			asks = append(asks, f.ID)
		}
	}
	if len(asks) != 2 {
		t.Fatalf("the apply emitted asks %v, want two", asks)
	}
	for _, id := range asks {
		if got := c.seen[id]; !slices.Equal(got, asks) {
			t.Errorf("the carrier of ask %d saw kept effects %v, want both asks %v", id, got, asks)
		}
	}
}

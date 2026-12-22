package corerun_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// StateIn reads a subject's state as an apply of the event would load it: with the subject's last
// minted id and the ask the runner keeps for it, so a core whose state holds what its kept effects
// name finds them. It applies nothing, spends no key and writes no row. A subject no apply has
// recorded reads empty.
//
// The fault it catches is a read that hands the core no kept effects (a load with an empty
// corerun.Kept, under which the kept ask reads as none and Minted as 0), which the workflow core
// refuses wherever an obligation is open.
func TestStateInLoadsTheKeptEffectsAndWritesNothing(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	runner := newTally(pool, clocktest.New(epoch))
	apply(t, runner, "s", "add", tallyEvent{Kind: "add", N: 3, Ask: true})
	events, effects := count(t, pool, `select count(*) from core_events`), count(t, pool, `select count(*) from core_effects`)

	var got, none tallyState
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if got, err = runner.StateIn(ctx, tx, "s", tallyEvent{Kind: "add", N: 1}); err != nil {
			return err
		}
		none, err = runner.StateIn(ctx, tx, "nobody", tallyEvent{})
		return err
	}); err != nil {
		t.Fatalf("StateIn: %v", err)
	}
	if want := (tallyState{Total: 3, Minted: 2, Asked: []core.EffectID{2}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("StateIn of s = %+v, want %+v: the total its table holds, the last minted id and the kept ask", got, want)
	}
	if !reflect.DeepEqual(none, tallyState{}) {
		t.Fatalf("StateIn of a subject no apply recorded = %+v, want the empty state", none)
	}
	if after := count(t, pool, `select count(*) from core_events`); after != events {
		t.Fatalf("StateIn spent keys: %d events, want %d", after, events)
	}
	if after := count(t, pool, `select count(*) from core_effects`); after != effects {
		t.Fatalf("StateIn changed the kept effects: %d, want %d", after, effects)
	}
	if got := total(t, pool, "s"); got != 3 {
		t.Fatalf("the tally of s after StateIn = %d, want 3: StateIn applies nothing", got)
	}
	if n := count(t, pool, `select count(*) from core_subjects where subject = 'nobody'`); n != 0 {
		t.Fatalf("StateIn recorded the subject it read: %d rows, want none", n)
	}
}

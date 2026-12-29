package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/wakepace"
)

func TestTheBootHandsTheClaimOwedLongestTheNextWaitingPlacePastASpentOne(t *testing.T) {
	t.Parallel()
	pacer := wakePaceOf(wakepace.New(testWakeRate, testWakeBurst, nil), newWaveClock()).Pacer
	spent := pacer.Join(wakepace.Second)
	if _, out := spent.Let(); !out {
		t.Fatal("the fresh pacer's first place waits, want it let out at its join")
	}
	first := pacer.Join(wakepace.Second)
	second := pacer.Join(wakepace.Second)
	pool := []*wakepace.Place{spent, first, second}

	place, next := handPlace(pool, 0)
	if place != first || next != 2 {
		t.Fatalf("the claim owed longest took %p up to slot %d, want the first place still waiting (%p)", place, next, first)
	}
	place, next = handPlace(pool, next)
	if place != second || next != len(pool) {
		t.Fatalf("the claim owed less took %p up to slot %d, want the place after it (%p)", place, next, second)
	}
	if place, end := handPlace(pool, next); place != nil || end != len(pool) {
		t.Fatalf("a pool with no place left waiting handed %p up to slot %d, want nil and %d", place, end, len(pool))
	}
	if !first.Before(second) {
		t.Fatal("the place handed to the claim owed longest does not go first")
	}
}

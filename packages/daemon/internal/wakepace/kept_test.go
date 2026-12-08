package wakepace

import "testing"

// Three places join the first queue at origin and are kept. Once the burst has refilled, three
// places join the second queue and a target the first, and the kept places return in the reverse
// of their join order: each goes back to its old position, ahead of the target, which joined the
// first queue after them, in the order of their original joins, and the target's estimate moves
// out by the three of them and the second queue's turn that the run of three first-queue turns
// then gives. Each returned place's Let names it kept, its join at origin and its turns counted
// from there; the target's names its own join. A pacer that put a returned place at the back of
// its queue, ordered returns by when they came back, or started a returned place's join again
// fails here.
func TestKeptPlacesReturnBeforeLaterJoinsAndMoveEstimates(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Second) // Spend the burst.
	var kept []KeptPlace
	for range 3 {
		position, waiting := p.Join(First).Keep()
		if !waiting {
			t.Fatal("a waiting place could not be kept")
		}
		kept = append(kept, position)
	}
	// The turn the first kept place reserved comes with no place waiting, and the bucket refills.
	clock.advance(2 * interval)
	if _, out := p.Join(Second).Let(); !out {
		t.Fatal("the place joined after the bucket refilled waits, want it let out at once")
	}
	for range 3 {
		p.Join(Second)
	}
	target := p.Join(First)
	if got := target.Estimate(); !got.Equal(turnAt(3)) {
		t.Fatalf("the target before the kept places return estimates %s, want %s", got, turnAt(3))
	}

	returned := make([]*Place, len(kept))
	for i := len(kept) - 1; i >= 0; i-- {
		returned[i] = kept[i].Rejoin(First)
	}
	if got := target.Estimate(); !got.Equal(turnAt(7)) {
		t.Fatalf("the target after the kept places return estimates %s, want %s", got, turnAt(7))
	}
	for i, place := range returned {
		if !place.Before(target) || !place.Estimate().Equal(turnAt(3+i)) {
			t.Fatalf("returned place %d estimates %s, before the target %t; want %s, before it",
				i, place.Estimate(), place.Before(target), turnAt(3+i))
		}
	}

	clock.advance(5 * interval)
	for i, place := range returned {
		let, out := place.Let()
		if !out || !let.KeptPlace || !let.JoinedAt.Equal(origin) || !let.At.Equal(turnAt(3+i)) || let.Turns != 2+i {
			t.Fatalf("returned place %d's let-out = %+v, out %t; want it kept, joined at %s, let out at %s after %d turns",
				i, let, out, origin, turnAt(3+i), 2+i)
		}
	}
	let, out := target.Let()
	if !out || let.KeptPlace || !let.JoinedAt.Equal(turnAt(2)) || !let.At.Equal(turnAt(7)) {
		t.Fatalf("the target's let-out = %+v, out %t; want it let out at its updated estimate %s, joined at %s and not kept",
			let, out, turnAt(7), turnAt(2))
	}
}

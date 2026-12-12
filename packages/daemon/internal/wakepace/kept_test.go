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

// A returned place's let-out spends the position, including copies from a later Keep of that
// place. Rejoining the spent position joins afresh behind a younger place, in the requested queue,
// with its own join time and turn count, and no kept-place flag.
//
// The negative control is a copy retaining the old position after its returned place is let out.
func TestALetOutReturnedPlaceSpendsItsKeptPosition(t *testing.T) {
	if !(KeptPlace{}).IsZero() {
		t.Fatal("the zero KeptPlace holds a position")
	}
	p, clock := newPacer(rate, 1)
	p.Join(Second) // Spend the burst.
	kept, waiting := p.Join(First).Keep()
	if !waiting || kept.IsZero() {
		t.Fatal("a waiting place could not be kept")
	}
	again, waiting := kept.Rejoin(First).Keep()
	if !waiting || kept.IsZero() || again.IsZero() {
		t.Fatal("keeping the returned place lost its unspent position")
	}
	returned := again.Rejoin(First)
	clock.advance(interval)
	if let, out := returned.Let(); !out || !let.KeptPlace || !let.JoinedAt.Equal(origin) {
		t.Fatalf("the returned place's let-out = %+v, out %t; want the kept position joined at %s", let, out, origin)
	}
	if !kept.IsZero() || !again.IsZero() {
		t.Fatal("a copy of the position still reads as kept after its returned place was let out")
	}

	clock.advance(interval / 2)
	younger := p.Join(Second)
	fresh := kept.Rejoin(Second)
	joined := clock.Now()
	if fresh.Queue() != Second || !younger.Before(fresh) || !fresh.JoinedAt().Equal(joined) {
		t.Fatalf("the spent position rejoined in %s at %s, behind the younger place %t; want a fresh join in Second at %s",
			fresh.Queue(), fresh.JoinedAt(), younger.Before(fresh), joined)
	}
	clock.advance(interval / 2)
	if _, out := younger.Let(); !out {
		t.Fatal("the younger place was not let out first")
	}
	if _, out := fresh.Let(); out {
		t.Fatal("the spent position reused its old turn ahead of the younger place")
	}
	clock.advance(interval)
	if let, out := fresh.Let(); !out || let.KeptPlace || !let.JoinedAt.Equal(joined) || let.Turns != 2 {
		t.Fatalf("the fresh place's let-out = %+v, out %t; want no kept position, join %s and two turns", let, out, joined)
	}
}

// Rejoining a position whose earlier returned place still waits gives that place up before the
// new one returns. The younger place counts one departure and one pass, and only the new return
// holds the position and takes its turn.
//
// The negative control is both returns waiting: the earlier one then estimates and takes a turn.
func TestRejoiningAKeptPositionGivesUpItsEarlierWaitingPlace(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Second) // Spend the burst.
	kept, waiting := p.Join(Second).Keep()
	if !waiting {
		t.Fatal("a waiting place could not be kept")
	}
	earlier := kept.Rejoin(Second)
	earlier.Bind(func(Let) { t.Error("the earlier returned place called its release after being replaced") })
	younger := p.Join(Second)
	returned := kept.Rejoin(Second)
	if !earlier.Estimate().IsZero() {
		t.Fatalf("the replaced place estimates %s, want the zero time", earlier.Estimate())
	}
	if newQ, first, second := p.Lengths(); newQ != 0 || first != 0 || second != 2 || !returned.Before(younger) {
		t.Fatalf("the queues hold %d New, %d First and %d Second places, the new return before the younger place %t; want only the new return and the younger place, in that order",
			newQ, first, second, returned.Before(younger))
	}
	earlier.Leave()
	if position, waiting := earlier.Keep(); waiting || !position.IsZero() {
		t.Fatal("the replaced place could be kept again")
	}
	if passed, left := younger.Waited(); passed != 1 || left != 1 {
		t.Fatalf("the younger place counted %d passes and %d leaves, want one of each", passed, left)
	}

	clock.advance(2 * interval)
	if let, out := earlier.Let(); out {
		t.Fatalf("the replaced place was let out: %+v", let)
	}
	if let, out := returned.Let(); !out || !let.KeptPlace || !let.At.Equal(turnAt(1)) || !let.JoinedAt.Equal(origin) {
		t.Fatalf("the new return's let-out = %+v, out %t; want the kept join at %s let out at %s", let, out, origin, turnAt(1))
	}
	if let, out := younger.Let(); !out || !let.At.Equal(turnAt(2)) {
		t.Fatalf("the younger place's let-out = %+v, out %t; want its turn at %s", let, out, turnAt(2))
	}
}

// An unspent position kept in First returns there even when Rejoin names Second, ahead of a
// first-queue place that joined later, retaining its original join time.
//
// The negative control is Rejoin putting the kept First position in the requested Second queue.
func TestAKeptFirstPositionReturnsToFirstWhenRejoiningSecond(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Second) // Spend the burst.
	kept, waiting := p.Join(First).Keep()
	if !waiting {
		t.Fatal("a waiting place could not be kept")
	}
	younger := p.Join(First)
	returned := kept.Rejoin(Second)
	if returned.Queue() != First || !returned.Before(younger) || !returned.JoinedAt().Equal(origin) {
		t.Fatalf("the returned place waits in %s, joined %s, before the younger place %t; want its kept First position at %s",
			returned.Queue(), returned.JoinedAt(), returned.Before(younger), origin)
	}
	clock.advance(interval)
	if let, out := returned.Let(); !out || !let.KeptPlace || let.Queue != First || !let.JoinedAt.Equal(origin) || let.Turns != 1 {
		t.Fatalf("the returned place's let-out = %+v, out %t; want its kept First position at %s and one turn", let, out, origin)
	}
	if _, out := younger.Let(); out {
		t.Fatal("the younger First place was let out before the kept First position")
	}
}

// An unspent position kept in New returns there whichever queue Rejoin names, ahead of a first
// start that joined after it and of the message waiting, retaining its original join time.
//
// The negative control is Rejoin putting a kept New position in the queue it names, behind the
// message waiting there or the younger first start.
func TestAKeptNewPositionReturnsToNewAheadOfLaterFirstStarts(t *testing.T) {
	t.Parallel()
	for _, q := range []Queue{Second, First} {
		p, clock := newPacer(rate, 1)
		p.Join(Second) // Spend the burst.
		kept, waiting := p.Join(New).Keep()
		if !waiting {
			t.Fatal("a waiting place could not be kept")
		}
		waitingMessage := p.Join(First)
		younger := p.Join(New)
		returned := kept.Rejoin(q)
		if returned.Queue() != New || !returned.Before(younger) || !returned.Before(waitingMessage) || !returned.JoinedAt().Equal(origin) {
			t.Fatalf("rejoined in %s, the returned place waits in %s, joined %s, before the younger first start %t and the message %t; want its kept New position at %s, before both",
				q, returned.Queue(), returned.JoinedAt(), returned.Before(younger), returned.Before(waitingMessage), origin)
		}
		clock.advance(interval)
		if let, out := returned.Let(); !out || !let.KeptPlace || let.Queue != New || !let.JoinedAt.Equal(origin) || let.Turns != 1 {
			t.Fatalf("rejoined in %s, the returned place's let-out = %+v, out %t; want its kept New position at %s and one turn", q, let, out, origin)
		}
		if _, out := younger.Let(); out {
			t.Fatalf("rejoined in %s, the younger first start was let out before the kept New position", q)
		}
	}
}

// An unspent position kept in Second or First returns to New when Rejoin names New, the greater of
// the two queues, at its kept join: ahead of a first start that joined after it and of the message
// waiting, retaining its original join time.
//
// The negative control is Rejoin putting a kept First position back in First whatever it names,
// which leaves it behind the younger first start.
func TestAKeptPositionRejoiningNewReturnsToNew(t *testing.T) {
	t.Parallel()
	for _, keptIn := range []Queue{Second, First} {
		p, clock := newPacer(rate, 1)
		p.Join(Second) // Spend the burst.
		kept, waiting := p.Join(keptIn).Keep()
		if !waiting {
			t.Fatal("a waiting place could not be kept")
		}
		waitingMessage := p.Join(First)
		younger := p.Join(New)
		returned := kept.Rejoin(New)
		if returned.Queue() != New || !returned.Before(younger) || !returned.Before(waitingMessage) || !returned.JoinedAt().Equal(origin) {
			t.Fatalf("kept in %s, the returned place waits in %s, joined %s, before the younger first start %t and the message %t; want New at its kept join %s, before both",
				keptIn, returned.Queue(), returned.JoinedAt(), returned.Before(younger), returned.Before(waitingMessage), origin)
		}
		clock.advance(interval)
		if let, out := returned.Let(); !out || !let.KeptPlace || let.Queue != New || !let.JoinedAt.Equal(origin) || let.Turns != 1 {
			t.Fatalf("kept in %s, the returned place's let-out = %+v, out %t; want it let out of New, joined at %s, after one turn", keptIn, let, out, origin)
		}
	}
}

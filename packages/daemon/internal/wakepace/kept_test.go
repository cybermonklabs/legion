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
	if first, second := p.Lengths(); first != 0 || second != 2 || !returned.Before(younger) {
		t.Fatalf("the queues hold %d First and %d Second places, the new return before the younger place %t; want only the new return and the younger place, in that order",
			first, second, returned.Before(younger))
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

func TestSavedPositionsKeepTheirOrderAcrossPacerBoots(t *testing.T) {
	t.Parallel()
	older, _ := newPacer(rate, 1)
	older.SetBoot(11)
	older.Join(Second)
	first, waiting := older.Join(Second).Keep()
	if !waiting || first.Save() == nil {
		t.Fatal("the first waiting place was not saved")
	}
	middle, _ := newPacer(rate, 1)
	middle.SetBoot(12)
	middle.Join(Second)
	second, waiting := middle.Join(Second).Keep()
	if !waiting || second.Save() == nil {
		t.Fatal("the second waiting place was not saved")
	}
	current, _ := newPacer(rate, 1)
	current.SetBoot(13)
	current.Join(Second)
	younger := current.Join(Second)
	recoveredSecond, err := current.Restore(*second.Save())
	if err != nil {
		t.Fatal(err)
	}
	recoveredFirst, err := current.Restore(*first.Save())
	if err != nil {
		t.Fatal(err)
	}
	returnedSecond := recoveredSecond.Rejoin(Second)
	returnedFirst := recoveredFirst.Rejoin(Second)
	if !returnedFirst.Before(returnedSecond) || !returnedSecond.Before(younger) {
		t.Fatal("saved positions did not return before later boots' joins")
	}
}

func TestInvalidSavedPositionsAreRefused(t *testing.T) {
	t.Parallel()
	p, _ := newPacer(rate, 1)
	valid := SavedPlace{Boot: 1, Sequence: 1, Queue: Second, JoinedAt: origin}
	for _, invalid := range []SavedPlace{
		{}, {Boot: -1, Sequence: 1, Queue: Second, JoinedAt: origin},
		{Boot: 1, TurnBoot: -1, Sequence: 1, Queue: Second, JoinedAt: origin},
		{Boot: 1, Sequence: 1, Queue: Queue(3), JoinedAt: origin},
		{Boot: 1, Sequence: 1, Queue: Second, JoinedAt: origin, Joined: -1},
	} {
		if _, err := p.Restore(invalid); err == nil {
			t.Fatalf("accepted invalid saved position %+v", invalid)
		}
	}
	if _, err := p.Restore(valid); err != nil {
		t.Fatalf("refused valid saved position: %v", err)
	}
}

func TestSavedPositionDoesNotReplaceAnAlreadyReleasedBootPlace(t *testing.T) {
	t.Parallel()
	older, _ := newPacer(rate, 1)
	older.SetBoot(1)
	older.Join(Second)
	kept, waiting := older.Join(Second).Keep()
	if !waiting {
		t.Fatal("the old position did not wait")
	}
	current, _ := newPacer(rate, 1)
	current.SetBoot(2)
	restored, err := current.Restore(*kept.Save())
	if err != nil {
		t.Fatal(err)
	}
	released := current.Join(Second)
	if _, out := released.Let(); !out {
		t.Fatal("the boot place was not let out by the burst")
	}
	if _, replaced := restored.ReplaceLaterBootPlace(released, Second); replaced {
		t.Fatal("the already released boot place was charged a second turn")
	}
	if restored.Save() == nil {
		t.Fatal("the refusal spent the saved position")
	}
}

func TestSavedPositionKeepsTheCarriedPlacesFirstQueue(t *testing.T) {
	t.Parallel()
	older, _ := newPacer(rate, 1)
	older.SetBoot(1)
	older.Join(Second)
	kept, waiting := older.Join(Second).Keep()
	if !waiting {
		t.Fatal("the old position did not wait")
	}
	current, _ := newPacer(rate, 1)
	current.SetBoot(2)
	current.Join(Second)
	carried := current.Join(First)
	restored, err := current.Restore(*kept.Save())
	if err != nil {
		t.Fatal(err)
	}
	returned, replaced := restored.ReplaceLaterBootPlace(carried, Second)
	if !replaced || returned.Queue() != First {
		t.Fatal("the saved position did not keep the carried place's First queue")
	}
}

func TestSavedPositionCountsTurnsAcrossRepeatedReturnsInTheNewBoot(t *testing.T) {
	t.Parallel()
	old, _ := newPacer(rate, 1)
	old.SetBoot(1)
	old.Join(Second)
	kept, waiting := old.Join(Second).Keep()
	if !waiting {
		t.Fatal("the old position did not wait")
	}
	current, clock := newPacer(rate, 1)
	current.SetBoot(2)
	current.Join(Second)
	current.Join(First)
	restored, err := current.Restore(*kept.Save())
	if err != nil {
		t.Fatal(err)
	}
	returned := restored.Rejoin(Second)
	clock.advance(interval)
	again, waiting := returned.Keep()
	if !waiting {
		t.Fatal("the returned place did not wait")
	}
	current.Join(First)
	clock.advance(interval)
	returned = again.Rejoin(Second)
	clock.advance(interval)
	if let, out := returned.Let(); !out || let.Turns != 3 {
		t.Fatalf("the returned position's let-out = %+v, out %t; want three turns", let, out)
	}
}

func TestSavedPositionDoesNotReplaceASameBootPlace(t *testing.T) {
	t.Parallel()
	p, _ := newPacer(rate, 1)
	p.SetBoot(1)
	p.Join(Second)
	kept, waiting := p.Join(Second).Keep()
	if !waiting {
		t.Fatal("the old position did not wait")
	}
	carried := p.Join(Second)
	if _, replaced := kept.ReplaceLaterBootPlace(carried, Second); replaced {
		t.Fatal("the saved position replaced a carried place from the same boot")
	}
	if carried.Estimate().IsZero() || kept.Save() == nil {
		t.Fatal("the refusal lost the carried place or the saved position")
	}
}

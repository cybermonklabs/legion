package wakepace

import "testing"

// A kept place that returned to its own class keeps its sequence when its issue's class changes
// before its turn: it moves to the same queue of the new class ahead of every place there that
// joined after its original join (dispatch://INFRA-8237 R2). A place that was never kept still
// goes to the back of its new class's queue, and a message mark still puts a returned kept place
// at the back of First, as it puts any place there.
//
// The negative control is Reclassify appending every place it moves, which puts the returned
// place behind the younger P0 place.
func TestAReturnedKeptPlaceKeepsItsSequenceThroughAClassChange(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Below, Second, Priority{}) // Spend the burst.
	old := p.Join(Below, Second, Priority{ResolvedPriority: "P2", Seq: 1})
	position, waiting := old.Keep()
	if !waiting {
		t.Fatal("a waiting place could not be kept")
	}
	younger := p.Join(P0, Second, Priority{ResolvedPriority: "P0", Seq: 2})
	returned := position.Rejoin(Below, Second, Priority{ResolvedPriority: "P2", Seq: 1})

	if !returned.Reclassify(P0, Priority{ResolvedPriority: "P0", Seq: 3}) {
		t.Fatal("the returned place does not wait")
	}
	if returned.Class() != P0 || returned.Queue() != Second || !returned.Before(younger) {
		t.Fatalf("the returned place is in %s %s, before the younger P0 place %t; want P0's Second ahead of it",
			returned.Class(), returned.Queue(), returned.Before(younger))
	}

	plain := p.Join(Below, Second, Priority{ResolvedPriority: "P2", Seq: 1})
	plain.Reclassify(P0, Priority{ResolvedPriority: "P0", Seq: 3})
	if !younger.Before(plain) {
		t.Fatal("a place never kept went ahead of an older place of its new class")
	}

	first := p.Join(P0, First, Priority{ResolvedPriority: "P0", Seq: 4})
	if !returned.Mark() || !first.Before(returned) {
		t.Fatal("a message mark did not put the returned kept place at the back of First")
	}

	clock.advance(2 * interval)
	let, out := returned.Let()
	if !out || !let.KeptPlace || !let.JoinedAt.Equal(origin) || let.Class != P0 || let.Queue != First || let.PrioritySeq != 3 {
		t.Fatalf("the returned place's let-out = %+v, out %t; want its kept join, P0's First and the observation applied", let, out)
	}
	if returned.Reclassify(Below, Priority{ResolvedPriority: "P3", Seq: 5}) {
		t.Fatal("Reclassify reports a let-out place as waiting")
	}
}

package wakepace

import (
	"testing"
	"time"
)

// joinRanked is letLog.join for a place of rank.
func (g *letLog) joinRanked(p *Pacer, q Queue, rank Rank, name string) *Place {
	pl := p.Join(q, rank)
	if let, ok := pl.Bind(func(let Let) { g.add(name, let) }); ok {
		g.add(name, let)
	}
	return pl
}

var (
	urgent = Rank{Ranked: true, Band: 0, Board: "m"}
	ahead  = Rank{Ranked: true, Band: 2, Board: "a"}
	behind = Rank{Ranked: true, Band: 2, Board: "b"}
)

// A place of a higher rank goes ahead of every waiting place of a lower one, whenever it joined, and
// the places of one rank keep the order of their joins: a lower band first, then a lower board rank,
// and a place whose rank was not read after every ranked one. A pacer that queued by join alone
// lets the urgent place out fourth.
func TestAPlaceOfAHigherRankGoesAheadAndOneRankKeepsItsJoinOrder(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	log.join(p, Second, "unranked")
	log.joinRanked(p, Second, behind, "behind 0")
	log.joinRanked(p, Second, ahead, "ahead 0")
	log.joinRanked(p, Second, behind, "behind 1")
	log.joinRanked(p, Second, urgent, "urgent")
	log.joinRanked(p, Second, ahead, "ahead 1")
	clock.advance(6 * interval)

	order := []string{"urgent", "ahead 0", "ahead 1", "behind 0", "behind 1", "unranked"}
	want := []entry{out("spent", Second, 0, 0)}
	for k, name := range order {
		want = append(want, out(name, Second, k+1, k+1))
	}
	log.check(t, want)
}

// A Mark moves a place to the back of its own rank in the first queue, ahead of the lower ranks
// waiting there, and a kept place returns ahead of the later joins of its rank only. A Mark that
// appended to the queue would let the marked place out last.
func TestAMarkAndAReturnKeepTheirRankInTheQueue(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	log.joinRanked(p, First, behind, "first behind")
	kept, waiting := log.joinRanked(p, First, ahead, "kept").Keep()
	if !waiting {
		t.Fatal("the place to keep was let out at its join")
	}
	log.joinRanked(p, First, ahead, "later ahead")
	marked := log.joinRanked(p, Second, urgent, "marked")
	if !marked.Mark() {
		t.Fatal("the mark did not move the place to the first queue")
	}
	returned := kept.Rejoin(First)
	returned.Bind(func(let Let) { log.add("kept", let) })
	clock.advance(4 * interval)

	order := []string{"marked", "kept", "later ahead", "first behind"}
	got := log.entries()
	if len(got) != len(order)+1 {
		t.Fatalf("let-outs = %v, want spent then %v", got, order)
	}
	for k, name := range order {
		if got[k+1].name != name {
			t.Fatalf("let-outs = %v, want spent then %v", got, order)
		}
	}
}

// A place its caller bound to a moment leaves its queue at that moment if it still waits then, with
// no turn of its own: the places ahead of it and behind it keep the turns the rate gives them, and
// those behind it count it as a place that left ahead of them. Its estimate is that moment while the
// turns ahead of it would come later. A pacer that ignored the bound lets the place out at its turn.
func TestAPlacePastItsBoundIsLetOutOutsideTheRate(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	log.join(p, Second, "other 0")
	log.join(p, Second, "other 1")
	bounded := log.join(p, Second, "bounded")
	log.join(p, Second, "other 2")
	by := turnAt(1).Add(interval / 2)

	bounded.LetOutBy(by, clock.Now())

	if got := bounded.Estimate(); !got.Equal(by) {
		t.Fatalf("the bounded place estimates %s, want its bound %s: the turns ahead of it come later", got, by)
	}
	clock.advance(4 * interval)
	want := []entry{
		out("spent", Second, 0, 0),
		out("other 0", Second, 1, 1),
		{"bounded", Let{At: by, Queue: Second, Turns: 1}},
		out("other 1", Second, 2, 2),
		out("other 2", Second, 3, 3),
	}
	log.check(t, want)
	for _, e := range log.entries() {
		if e.let.Overdue != (e.name == "bounded") {
			t.Fatalf("%s reads overdue %t, want only the bounded place's let-out overdue", e, e.let.Overdue)
		}
	}
}

// A bound that has come already lets the place out where it is set, before its caller binds a
// release, so the caller runs the wake itself; a place let out already is left as it is.
func TestABoundThatHasComeLetsThePlaceOutAtOnce(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Second, Rank{})
	pl := p.Join(Second, ahead)
	clock.advance(interval / 2)

	pl.LetOutBy(clock.Now().Add(-time.Minute), clock.Now())

	let, out := pl.Bind(func(Let) { t.Error("the release of a place let out before its bind was called") })
	if !out || !let.Overdue || !let.At.Equal(clock.Now()) {
		t.Fatalf("Bind after a bound that had come = %+v, %t; want the place let out overdue at %s", let, out, clock.Now())
	}
	pl.LetOutBy(clock.Now().Add(time.Minute), clock.Now())
	if again, _ := pl.Let(); again != let {
		t.Fatalf("a second bound changed the let-out to %+v, want %+v", again, let)
	}
}

// A bound judges whether its moment has come by its caller's reading of the clock, and a bound that
// has come lets the place out at that reading: the pacer reads its own clock only at a Join and at a
// turn, which is what a caller that counts its joins by the reads relies on. A bound that read the
// pacer's clock would count as a join there.
func TestABoundTakesItsCallersNowAndReadsNoClockOfItsOwn(t *testing.T) {
	clock := newPaceClock()
	reads := 0
	p := NewPacer(New(rate, 1, nil), func() time.Time { reads++; return clock.Now() }, clock.At)
	p.Join(Second, Rank{})
	waiting, overdue := p.Join(Second, Rank{}), p.Join(Second, Rank{})
	joins, caller := reads, clock.Now().Add(time.Second)

	waiting.LetOutBy(caller.Add(time.Minute), caller)
	overdue.LetOutBy(caller.Add(-time.Minute), caller)

	if reads != joins {
		t.Fatalf("the two bounds read the pacer's clock %d times, want none", reads-joins)
	}
	if let, out := overdue.Let(); !out || !let.Overdue || !let.At.Equal(caller) {
		t.Fatalf("the place whose bound had come is %+v, %t; want it let out overdue at its caller's now %s", let, out, caller)
	}
}

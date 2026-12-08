package wakepace

import (
	"sync"
	"testing"
)

func TestP0AndBelowClassesKeepIndependentQueueSharesAndEstimates(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Below, Second, Priority{}) // Spend the burst, with both run counts zero.
	var queues [2][2][]*Place
	observations := [2]Priority{{ResolvedPriority: "P2", Seq: 22}, {ResolvedPriority: "P0", Seq: 11}}
	for _, class := range []Class{P0, Below} {
		for _, q := range []Queue{First, Second} {
			count := 18
			if q == Second {
				count = 6
			}
			for range count {
				queues[class][q] = append(queues[class][q], p.Join(class, q, observations[class]))
			}
		}
	}
	// For 32 turns both classes wait: 24 P0 turns and 8 below. Then Below
	// alone takes its remaining 16 turns. Each class has 18 First and 6 Second.
	var schedule []*Place
	var classTurns [2]int
	for turn := 1; turn <= 48; turn++ {
		class := Below
		if turn <= 32 && turn%4 != 0 {
			class = P0
		}
		classTurns[class]++
		q := First
		if classTurns[class]%4 == 0 {
			q = Second
		}
		schedule = append(schedule, queues[class][q][0])
		queues[class][q] = queues[class][q][1:]
	}
	for i, place := range schedule {
		if got, want := place.Estimate(), turnAt(i+1); !got.Equal(want) {
			t.Fatalf("place %d estimate = %s, want %s", i, got, want)
		}
		if i > 0 && !schedule[i-1].Before(place) {
			t.Fatalf("place %d is not before place %d", i-1, i)
		}
	}
	waiting := [2]int{24, 24}
	p0Run := 0
	for i, place := range schedule {
		clock.advance(interval)
		let, out := place.Let()
		if !out || !let.At.Equal(turnAt(i+1)) {
			t.Fatalf("turn %d let = %+v, out %t", i+1, let, out)
		}
		if let.P0Waiting != waiting[P0] || let.BelowWaiting != waiting[Below] || let.P0Run != p0Run {
			t.Fatalf("turn %d snapshot = %+v, want waiting %v and p0Run %d", i+1, let, waiting, p0Run)
		}
		observation := observations[let.Class]
		if let.ResolvedPriority != observation.ResolvedPriority || let.PrioritySeq != observation.Seq {
			t.Fatalf("turn %d lost its applied priority: %+v", i+1, let)
		}
		waiting[let.Class]--
		if let.Class == P0 {
			p0Run++
		} else {
			p0Run = 0
		}
		if i == 15 {
			for j := i + 1; j < len(schedule); j++ {
				if got := schedule[j].Estimate(); !got.Equal(turnAt(j + 1)) {
					t.Fatalf("mid-run estimate of place %d = %s, want %s", j, got, turnAt(j+1))
				}
			}
		}
	}
}

func TestP0RunCountsAloneAndResetsAtEveryBelowLetOut(t *testing.T) {
	p, clock := newPacer(rate, 1)
	priority := Priority{ResolvedPriority: "P0", Seq: 1}
	p.Join(P0, Second, priority)
	p.Join(P0, Second, priority)
	p.Join(P0, Second, priority)
	clock.advance(2 * interval)
	below := p.Join(Below, Second, Priority{ResolvedPriority: "P1", Seq: 2})
	urgent := p.Join(P0, First, priority)
	if !below.Before(urgent) {
		t.Fatal("a below class joining after three P0 let-outs did not get the next turn")
	}
	clock.advance(interval)
	let, out := below.Let()
	if !out || let.P0Run != 3 || let.Class != Below {
		t.Fatalf("below let = %+v, out %t; want p0Run 3", let, out)
	}
	clock.advance(interval)
	let, out = urgent.Let()
	if !out || let.P0Run != 0 || let.Class != P0 {
		t.Fatalf("P0 let after below = %+v, out %t; want p0Run 0", let, out)
	}
	// A below-only let-out also resets the run, even though P0 is empty. Two more P0 let-outs
	// bring the run back to 3 first, so a pacer that skips that reset gives the next turn below P0.
	p.Join(P0, Second, priority)
	p.Join(P0, Second, priority)
	clock.advance(2 * interval)
	belowOnly := p.Join(Below, First, Priority{})
	clock.advance(interval)
	if let, out := belowOnly.Let(); !out || let.P0Run != 3 || let.P0Waiting != 0 || let.Class != Below {
		t.Fatalf("below-only let = %+v, out %t; want it let out alone after three P0 let-outs in a row", let, out)
	}
	p0 := p.Join(P0, Second, priority)
	other := p.Join(Below, First, Priority{})
	if !p0.Before(other) {
		t.Fatal("a P0 joining after a below-only turn did not get the next turn")
	}
}

func TestReclassificationMovesOnlyWaitingPlacesAndKeepsTurnObservation(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Below, Second, Priority{})
	older := p.Join(Below, First, Priority{ResolvedPriority: "P1", Seq: 3})
	moving := p.Join(Below, Second, Priority{ResolvedPriority: "P2", Seq: 4})
	moving.Reclassify(P0, Priority{ResolvedPriority: "P0", Seq: 5})
	if moving.Class() != P0 || moving.Queue() != Second || !moving.Before(older) {
		t.Fatal("a priority change did not move the waiting place to the same queue of P0")
	}
	moving.Mark()
	if moving.Queue() != First {
		t.Fatal("a message mark did not move the P0 place to First")
	}
	clock.advance(interval)
	let, out := moving.Let()
	if !out || let.Class != P0 || let.Queue != First || let.PrioritySeq != 5 || let.ResolvedPriority != "P0" {
		t.Fatalf("reprioritized let = %+v, out %t", let, out)
	}
	moving.Reclassify(Below, Priority{ResolvedPriority: "P3", Seq: 6})
	moving.Mark()
	moving.Leave()
	if after, out := moving.Let(); !out || after != let {
		t.Fatalf("a later issue event changed an already-let-out place: before %+v, after %+v", let, after)
	}
}

func TestKeptPlacesReturnBeforeLaterJoinsAndMoveEstimates(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Below, Second, Priority{})
	var kept []KeptPlace
	for range 3 {
		place := p.Join(Below, First, Priority{})
		position, waiting := place.Keep()
		if !waiting {
			t.Fatal("a waiting place could not be kept")
		}
		kept = append(kept, position)
	}
	for range 20 {
		p.Join(P0, Second, Priority{ResolvedPriority: "P0", Seq: 1})
	}
	target := p.Join(Below, First, Priority{})
	if got := target.Estimate(); !got.Equal(turnAt(4)) {
		t.Fatalf("target before returned places estimates %s, want %s", got, turnAt(4))
	}
	clock.advance(2 * interval)
	returned := make([]*Place, len(kept))
	for i := len(kept) - 1; i >= 0; i-- {
		returned[i] = kept[i].Rejoin(Below, First, Priority{ResolvedPriority: "P2", Seq: 2})
	}
	if got := target.Estimate(); !got.Equal(turnAt(16)) {
		t.Fatalf("target after returned places estimates %s, want %s", got, turnAt(16))
	}
	for i, place := range returned {
		if !place.Before(target) || !place.Estimate().Equal(turnAt(4*(i+1))) {
			t.Fatalf("returned place %d estimates %s, want %s before target", i, place.Estimate(), turnAt(4*(i+1)))
		}
	}
	clock.advance(14 * interval)
	for _, place := range returned {
		let, out := place.Let()
		if !out || !let.KeptPlace || !let.JoinedAt.Equal(origin) || let.PrioritySeq != 2 {
			t.Fatalf("returned place lost its old join or new observation: %+v, out %t", let, out)
		}
	}
	if let, out := target.Let(); !out || !let.At.Equal(turnAt(16)) {
		t.Fatalf("target = %+v, out %t; want its updated estimate", let, out)
	}
}

func TestReclassifyAndLetOutCaptureOneWholeObservation(t *testing.T) {
	for range 100 {
		p, clock := newPacer(rate, 1)
		p.Join(Below, Second, Priority{})
		place := p.Join(Below, First, Priority{ResolvedPriority: "P2", Seq: 1})
		start := make(chan struct{})
		var both sync.WaitGroup
		both.Add(2)
		go func() {
			defer both.Done()
			<-start
			place.Reclassify(P0, Priority{ResolvedPriority: "P0", Seq: 2})
		}()
		go func() {
			defer both.Done()
			<-start
			clock.advance(interval)
		}()
		close(start)
		both.Wait()
		let, out := place.Let()
		if !out {
			t.Fatal("the one waiting place was not let out")
		}
		if let.Class == P0 {
			if let.ResolvedPriority != "P0" || let.PrioritySeq != 2 || let.P0Waiting != 1 || let.BelowWaiting != 0 {
				t.Fatalf("torn P0 observation: %+v", let)
			}
		} else if let.ResolvedPriority != "P2" || let.PrioritySeq != 1 || let.P0Waiting != 0 || let.BelowWaiting != 1 {
			t.Fatalf("torn below observation: %+v", let)
		}
		place.Reclassify(Below, Priority{ResolvedPriority: "P3", Seq: 3})
		if after, _ := place.Let(); after != let {
			t.Fatalf("immutable turn changed from %+v to %+v", let, after)
		}
	}
}

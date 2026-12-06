package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// The boot's pass takes each relaunch its place before it posts any launch (placeRelaunches,
// launchUnfinished), so between the two the place is the boot's and no machine's wake. A priority
// committed in that gap still moves the place, which the pass took through the claim's machine
// (supervise.Machine.JoinWakePlace): the relaunch of the issue raised to P0 goes ahead of the one
// owed longer below P0, and its turn records the observation applied.
//
// The negative control is the pass joining its places itself, from a class it read: the raised
// claim's place then waits below P0, behind the other.
func TestAPriorityCommittedBeforeTheBootHandsItsPlaceOverMovesThatPlace(t *testing.T) {
	t.Parallel()
	const n = 2
	r := newBootRig(t, n, &outboxClaimStore{})
	if _, out := r.pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{}).Let(); !out {
		t.Fatal("the fresh pacer's first place waits, want it let out at its join")
	}
	ctx := store.ForConcurrentWorker(context.Background())
	launches := make([]*bootRelaunch, 0, n)
	for _, c := range r.claims {
		m, _ := r.sup.Machine(c.Token)
		l := &bootRelaunch{token: c.Token, m: m, release: r.s.releaseUnfinishedClaim(ctx, c.Token, m)}
		if l.release != releaseQueued {
			t.Fatalf("the release of %s ended %d, want it queued", c.Token, l.release)
		}
		launches = append(launches, l)
	}
	r.s.placeRelaunches(launches)
	raised, owedLonger := launches[0], launches[1]
	if !owedLonger.place.Before(raised.place) {
		t.Fatal("the claim owed longest does not hold the earlier place")
	}

	priority := issueWakePriority{class: wakepace.P0, priority: wakepace.Priority{ResolvedPriority: "P0", Seq: 9}}
	r.sup.priorityChanged(r.claims[0].Issue, priority)

	if raised.place.Class() != wakepace.P0 || !raised.place.Before(owedLonger.place) {
		t.Fatalf("the raised claim's place is %s, before the other %t; want P0, ahead",
			raised.place.Class(), raised.place.Before(owedLonger.place))
	}
	for _, l := range launches {
		if err := l.m.Handle(ctx, supervise.RequestSpawn{Claim: l.token, Place: l.place, Unfinished: true}); err != nil {
			t.Fatalf("launch %s at its place: %v", l.token, err)
		}
	}
	r.wantWaitingAt(0, 1)
	r.wantWaitingAt(1, 2)
	r.clock.advance(testWakeInterval)
	raised.m.Wait()
	r.wantSpawned(0)
	if let, out := raised.place.Let(); !out || let.Class != wakepace.P0 || let.PrioritySeq != 9 || let.ResolvedPriority != "P0" {
		t.Fatalf("the raised claim's turn = %+v, out %t; want the P0 observation applied before it", let, out)
	}
}

// A claim whose release the store refused keeps its place, no machine's wake, until the sweep
// that retries it (launchUnfinished, placeRelaunches). A priority committed meanwhile moves that
// place, which the claim's machine holds for it, so the retried relaunch waits at it in the new
// class and its turn records the observation.
//
// The negative control is a refused claim's place held by nothing between sweeps: it then waits
// below P0 at its old turn.
func TestARefusedReleasesKeptPlaceFollowsAPriorityChangeBeforeTheRetry(t *testing.T) {
	t.Parallel()
	const n = 4
	refusing := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, refusing)
	third := r.claims[1]
	refusing.refuse = map[claim.Token]bool{third.Token: true}
	refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims)))
	kept, ok := refused[third.Token]
	if len(refused) != 1 || !ok || !kept.Estimate().Equal(r.start.Add(2*testWakeInterval)) {
		t.Fatalf("the relaunch refused %v, want only %s, keeping its place due two intervals on", refused, third.Token)
	}

	r.sup.priorityChanged(third.Issue, issueWakePriority{class: wakepace.P0, priority: wakepace.Priority{ResolvedPriority: "P0", Seq: 5}})

	if kept.Class() != wakepace.P0 || !kept.Estimate().Equal(r.start.Add(testWakeInterval)) {
		t.Fatalf("the refused claim's kept place is %s, due %s; want P0 at the next turn", kept.Class(), kept.Estimate())
	}
	r.wantWaitingAt(2, 2)
	r.wantWaitingAt(0, 3)
	r.clock.advance(bootRigProbe)
	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v", again)
	}
	r.wantWaitingAt(1, 1)
	r.clock.advance(testWakeInterval - bootRigProbe)
	m, _ := r.sup.Machine(third.Token)
	m.Wait()
	r.wantSpawned(n-1, 1)
	if let, out := kept.Let(); !out || let.Class != wakepace.P0 || let.PrioritySeq != 5 {
		t.Fatalf("the retried relaunch's turn = %+v, out %t; want the P0 observation applied while it was refused", let, out)
	}
}

// The retry's pool hands the places still waiting to the claims owed longest, so a place the
// pass took for one claim can go to another (placeRelaunches). From then on only the claim that
// holds the place moves it: a priority change of the claim it was first taken for moves that
// claim's own place, and leaves the handed place where it is.
//
// The negative control is the handed place left among the first claim's places: that claim's
// priority change then moves another claim's place.
func TestABootPlaceHandedToAnotherClaimFollowsOnlyThatClaimsPriority(t *testing.T) {
	t.Parallel()
	const n = 4
	refusing := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, refusing)
	refusing.refuse = map[claim.Token]bool{}
	for _, c := range r.claims {
		refusing.refuse[c.Token] = true
	}
	refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims)))
	if len(refused) != n {
		t.Fatalf("the relaunch refused %v, want all %d claims", refused, n)
	}
	handed := refused[r.claims[1].Token]
	r.clock.advance(testWakeInterval + testWakeInterval/2)
	if _, out := handed.Let(); out {
		t.Fatal("the place the pass took for the third claim owed was let out before the retry")
	}
	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v", again)
	}
	// The claim owed longest waits at the earliest place still waiting, the one first taken for
	// the third claim owed (TestABootRelaunchRefusedAcrossPassingTurnsKeepsTheOwedOrder).
	r.wantWaitingAt(n-1, 2)
	if !handed.Estimate().Equal(r.start.Add(2 * testWakeInterval)) {
		t.Fatalf("the handed place is due %s, want the second turn", handed.Estimate())
	}

	r.sup.priorityChanged(r.claims[1].Issue, issueWakePriority{class: wakepace.P0, priority: wakepace.Priority{ResolvedPriority: "P0", Seq: 3}})
	if handed.Class() != wakepace.Below {
		t.Fatal("the priority change of the claim the place was first taken for moved it after it went to another claim")
	}
	r.sup.priorityChanged(r.claims[n-1].Issue, issueWakePriority{class: wakepace.P0, priority: wakepace.Priority{ResolvedPriority: "P0", Seq: 4}})
	if handed.Class() != wakepace.P0 {
		t.Fatal("the priority change of the claim that holds the place did not move it")
	}
}

// The retry's pool is sorted before it is handed out, and the pacer can let a pooled place out in
// between: nothing is bound to it, so that turn is spent. The claim owed longest then takes the
// next place still waiting, and the claim after it the place after that, rather than the claim owed
// longest joining afresh behind the claim owed less (handPlace). A place handed across claims moves
// from then on with its new claim's priority alone.
//
// The negative control is the claim owed longest joining afresh where its slot was spent: it then
// waits behind the claim owed less, which took the next slot.
func TestTheBootHandsTheClaimOwedLongestTheNextWaitingPlacePastASpentOne(t *testing.T) {
	t.Parallel()
	r := newBootRig(t, 2, &outboxClaimStore{})
	oldest, _ := r.sup.Machine(r.claims[1].Token)
	newer, _ := r.sup.Machine(r.claims[0].Token)
	// The fresh pacer lets its first place out at its join, with nothing bound to it: the pool's
	// first slot, spent after the sort.
	spent := oldest.JoinWakePlace(wakepace.Second)
	if _, out := spent.Let(); !out {
		t.Fatal("the fresh pacer's first place waits, want it let out at its join")
	}
	first := newer.JoinWakePlace(wakepace.Second)
	second := oldest.JoinWakePlace(wakepace.Second)
	pool := []*wakepace.Place{spent, first, second}
	holders := map[*wakepace.Place]*supervise.Machine{spent: oldest, first: newer, second: oldest}

	place, next := handPlace(pool, 0, holders, oldest)
	if place != first || next != 2 {
		t.Fatalf("the claim owed longest took %p up to slot %d, want the first place still waiting (%p)", place, next, first)
	}
	place, next = handPlace(pool, next, holders, newer)
	if place != second || next != len(pool) {
		t.Fatalf("the claim owed less took %p up to slot %d, want the place after it (%p)", place, next, second)
	}
	if place, end := handPlace(pool, next, holders, oldest); place != nil || end != len(pool) {
		t.Fatalf("a pool with no place left waiting handed %p", place)
	}
	if !first.Before(second) {
		t.Fatal("the place handed to the claim owed longest does not go first")
	}

	r.sup.priorityChanged(r.claims[0].Issue, issueWakePriority{class: wakepace.P0, priority: wakepace.Priority{ResolvedPriority: "P0", Seq: 3}})
	if first.Class() != wakepace.Below || second.Class() != wakepace.P0 {
		t.Fatalf("after the newer claim's priority change the place it gave up is %s and the place it took %s; want below and P0",
			first.Class(), second.Class())
	}
}

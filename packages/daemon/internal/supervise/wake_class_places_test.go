package supervise

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// The daemon hands a machine each committed observation of its issue's priority from the hook of
// the commit that wrote the issue (internal/daemon's priorityChanged), and that commit can be a
// fact this machine's own decision applies: a claim's ready is applied as a workflow fact inside
// the decision that wrote it (durableWrite, then internal/daemon's claimDurableState and
// terminal), and the issue write that fact commits notifies every machine of the issue. The
// observation is applied without the decision's lock, so the decision ends and the machine holds
// the observation.
//
// The negative control is SetWakePriority taking the machine's decision lock: the ready's
// decision then waits on itself, and the test fails at the bounded wait.
func TestAPriorityCommittedInsideTheClaimsOwnDecisionIsAppliedWithoutWaitingForIt(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	h.reach(StateRegistered)
	applied := wakepace.Priority{ResolvedPriority: "P0", Seq: 7}
	h.m.OnDurableState(func(_ Claim, state ClaimState) {
		if state == StateReady {
			h.m.SetWakePriority(wakepace.P0, applied)
		}
	})
	ready := RequestReady{Claim: h.token, Generation: h.generation(), Session: session}
	decided := make(chan error, 1)
	go func() { decided <- h.m.Handle(h.ctx, ready) }()

	if err := testwait.ReceiveWithin(t, helperWait(t), "the ready's decision",
		"the priority its own commit applied waited on the decision that made that commit", decided); err != nil {
		t.Fatal(err)
	}
	h.wantState(StateReady)
	if class, priority := h.m.WakePriority(); class != wakepace.P0 || priority != applied {
		t.Fatalf("the machine holds %s %+v, want the observation its own decision's commit applied", class, priority)
	}
}

// A claim's launch can wait at two places at once: the place the boot's pass took for a recorded
// death's relaunch, and the later place the runtime's own report of that death parked its relaunch
// at before the boot's replay (takeEarlierPlace). Both are the claim's, so a priority committed
// in between moves both, and the replay still moves the relaunch to the boot's place, now in the
// new class, where the relaunch runs.
//
// The negative control is the machine moving only its wake's place: the boot's place then waits
// below P0 behind the report's P0 place, and the replay keeps the relaunch at the report's place.
func TestAPriorityChangeMovesBothTheBootsPlaceAndTheReportsLaterWake(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	queueAhead(h, 1)
	dead := h.locator()
	h.observe(runtime.Gone)
	h.restart()
	pacer := h.deps.WakePace.Pacer
	queueAhead(h, 1)
	boot := h.m.JoinWakePlace(wakepace.First)
	firstAhead(pacer, 3)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
	report := waitingPlace(t, h.m)
	if report == boot || !boot.Before(report) {
		t.Fatal("the report's relaunch does not wait behind the boot's place")
	}

	priority := wakepace.Priority{ResolvedPriority: "P0", Seq: 4}
	h.m.SetWakePriority(wakepace.P0, priority)
	if boot.Class() != wakepace.P0 || report.Class() != wakepace.P0 || !boot.Before(report) {
		t.Fatalf("after the priority change the boot's place is %s and the report's %s; want both P0, the boot's ahead",
			boot.Class(), report.Class())
	}

	h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation, Place: boot})
	if waitingPlace(t, h.m) != boot {
		t.Fatal("the replay did not move the relaunch to the boot's place")
	}
	if !report.Estimate().IsZero() {
		t.Fatal("the report's place still waits after the replay moved the relaunch")
	}
	h.advanceToTurn(h.m)
	h.wantStarts(h.token, 2)
	h.wantWakeLine(h.token, "class=p0", "prioritySeq=4", "queue=message")
}

// Only the controller's or the operator's suspension or stop keeps a waiting launch's position, and
// that position lasts until the claim's next let-out or ready agent. A returned launch that the
// daemon's own suspension then ends — its issue closed while it waited — gives up the place it
// waited at, and the position stays the claim's: the launch a later resume raises takes it again,
// ahead of a place that joined after the daemon's suspension, and runs before that place.
//
// The negative control is letGo ending the kept position wherever its cause keeps none: the
// machine then holds no position after the daemon's suspension, and the next launch joins the back
// of its queue, behind the later place.
func TestADaemonSuspensionOfAReturnedLaunchLeavesItsKeptPositionToTheNextLaunch(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "restart this agent"})
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	returned := waitingPlace(t, h.m)

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "the issue closed"})

	h.wantState(StateSuspended)
	h.m.mu.Lock()
	kept := h.m.keptPlace
	h.m.mu.Unlock()
	if kept == nil || !returned.Estimate().IsZero() {
		t.Fatalf("after the daemon's suspension the machine keeps %+v and the returned place estimates %s; want the position kept and the place given up",
			kept, returned.Estimate())
	}

	later := pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	next := waitingPlace(t, h.m)
	if !next.JoinedAt().Equal(returned.JoinedAt()) || !next.Before(later) {
		t.Fatalf("the next launch joined %s and waits until %s, the later place until %s; want the kept join %s, ahead of the later place",
			next.JoinedAt(), next.Estimate(), later.Estimate(), returned.JoinedAt())
	}
	h.advanceToTurn(h.m)
	h.wantStarts(h.token, 1)
	if _, out := later.Let(); out {
		t.Fatal("the place that joined after the daemon's suspension was let out with the claim's launch")
	}
	h.wantWakeLine(h.token, "paced=true", "keptPlace=true")
}

// The operator's retry of a claim whose returned launch waits at its kept position runs that
// launch at once, spending no turn of the pacing, and the line it writes names the kept position
// it took (runDroppedLaunchForRetry, runWake).
//
// The negative control is the run's let-out forgetting the kept position before the line is
// written: the line then names no keptPlace.
func TestAnOperatorsRetryOfAReturnedWaitingLaunchNamesItsKeptPlace(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "restart this agent"})
	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	waitingPlace(t, h.m)
	younger := pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})

	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})

	h.wantStarts(h.token, 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the operator's retry left wake %+v waiting", *held)
	}
	if _, out := younger.Let(); out {
		t.Fatal("the operator's unpaced retry spent a paced turn")
	}
	h.wantWakeLine(h.token, "paced=false", "keptPlace=true")
	h.m.mu.Lock()
	kept := h.m.keptPlace
	h.m.mu.Unlock()
	if kept != nil {
		t.Fatal("the machine kept the position after the retry ran the launch")
	}
}

// A place joined for the claim beside a priority change of its issue ends in the class of that
// change: the read of the class, the join and the place's entry among the claim's places are one
// step against the change (JoinWakePlace, SetWakePriority).
//
// The negative control is the join reading the class and entering the place in two steps: a
// change between them is lost to that place.
func TestAPlaceJoinedBesideAPriorityChangeTakesTheChange(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	h.deps.WakePace.Pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	for seq := int64(1); seq <= 100; seq++ {
		class := wakepace.Class(seq % 2)
		var place *wakepace.Place
		start := make(chan struct{})
		var both sync.WaitGroup
		both.Add(2)
		go func() {
			defer both.Done()
			<-start
			place = h.m.JoinWakePlace(wakepace.Second)
		}()
		go func() {
			defer both.Done()
			<-start
			h.m.SetWakePriority(class, wakepace.Priority{Seq: seq})
		}()
		close(start)
		both.Wait()
		if place.Class() != class {
			t.Fatalf("change %d: the place joined beside it is %s, want %s", seq, place.Class(), class)
		}
		place.Leave()
	}
}

// Every paced let-out names the moment its place first joined the pacing (joinedAt), a place no
// position was kept for among them, and neither a message mark nor a change of its issue's class
// moves that moment or the turns counted from it: the launch here waits a turn, is marked once the
// clock has moved, moves to P0 later still, and its line names its first join and both turns.
//
// The negative control is joinedAt named for a kept place alone, or a mark or a change of class
// that starts the place's join again.
func TestAPacedLetOutNamesItsFirstJoinThroughAMarkAndAClassChange(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{}) // Spend the burst.
	pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	h.must(RequestSpawn{Claim: h.token})
	place := waitingPlace(t, h.m)
	joined := place.JoinedAt()

	h.clock.Advance(wakeInterval + wakePart)
	if _, out := place.Let(); out || place.Queue() != wakepace.Second {
		t.Fatal("the launch did not wait out the turn ahead of it in the second queue")
	}
	h.must(MessageMarked{Claim: h.token, At: h.clock.Now()})
	if place.Queue() != wakepace.First {
		t.Fatal("the mark did not move the launch to the first queue")
	}
	h.clock.Advance(time.Second)
	h.m.SetWakePriority(wakepace.P0, wakepace.Priority{ResolvedPriority: "P0", Seq: 3})
	if place.Class() != wakepace.P0 {
		t.Fatal("the change of class did not move the launch to P0")
	}

	h.advanceToTurn(h.m)

	let, out := place.Let()
	if !out || let.KeptPlace || !let.JoinedAt.Equal(joined) || let.Turns != 2 {
		t.Fatalf("the launch's turn = %+v, out %t; want its first join %s and two turns, no kept place", let, out, joined)
	}
	line := h.wantWakeLine(h.token, "class=p0", "queue=message", "turnsWaited=2",
		"joinedAt="+joined.Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00"))
	if strings.Contains(line, "keptPlace") {
		t.Fatalf("a launch that took no kept position names one: %s", line)
	}
}

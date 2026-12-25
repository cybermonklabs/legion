package catchup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// admissionClock is a slot clock a test sets by hand.
type admissionClock struct{ at time.Duration }

func (c *admissionClock) Now() time.Duration { return c.at }

func (*admissionClock) After(time.Duration) <-chan struct{} { return nil }

// admissionService is a replica's admission on a clock of the test's, with no slot covered.
func admissionService() (*Service, *admissionClock) {
	clock := &admissionClock{}
	s := &Service{stop: make(chan struct{}), registry: metrics.New(), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.slots = newRateSlots(s, clock)
	s.storedReadRefusals = s.registry.NewCounter(StoredReadRefusalsSeries, "Admission refusals.")
	s.admittedReads = s.registry.NewCounter(StoredReadsSeries, "Admitted reads.")
	s.admission = newReadAdmission(s)
	return s, clock
}

// admissionSlots sets the clock to at and makes the replica cover slots 0 to count-1 from at, as a
// change of the slots does (rateSlots.write, share, dropAll).
func admissionSlots(s *Service, clock *admissionClock, at time.Duration, count int) {
	clock.at = at
	s.slots.mu.Lock()
	s.slots.accountLocked(at)
	for i := range s.slots.slots {
		s.slots.slots[i] = rateSlot{}
		if i < count {
			s.slots.slots[i] = rateSlot{phase: slotHeld, acked: at}
		}
	}
	s.slots.clampAdmissionLocked(at)
	observed := s.slots.takeObservedLocked()
	s.slots.mu.Unlock()
	observed.tell()
}

// loadEvent is what a load observer is told: a change of the count of slots covered, or a token
// with the count of slots it covered.
type loadEvent struct {
	token bool
	held  int
	at    time.Duration
	order uint64
}

// observeLoad records each change of s's slots covered and each token in the order they are told.
func observeLoad(s *Service) *[]loadEvent {
	events := new([]loadEvent)
	s.slots.loadChanges = append(s.slots.loadChanges, func(held int, at time.Duration, order uint64) {
		*events = append(*events, loadEvent{held: held, at: at, order: order})
	})
	s.hooks.readAdmitted = func(_ listenerwire.CatchupStoredReadKind, slots []int, at time.Duration, order uint64) {
		*events = append(*events, loadEvent{token: true, held: len(slots), at: at, order: order})
	}
	return events
}

// takeAdmission fails t unless a read of kind is admitted where want is true, and refused where it
// is false.
func takeAdmission(t *testing.T, s *Service, kind listenerwire.CatchupStoredReadKind, want bool) {
	t.Helper()
	release, refusal := s.admission.admit(kind, "one.context")
	if (refusal == nil) != want {
		t.Fatalf("admit(%s) refusal = %+v, want admitted %t", kind, refusal, want)
	}
	if release != nil {
		release()
	}
}

// A take of slots refills nothing for the time before it: 2 ms at 24 slots is 0.53 of a session
// read, and 1 ms more at 72 slots makes 1.31, so one read is admitted and the next refused, where
// 3 ms at 72 slots would admit two.
func TestAdmissionAccountsTheOldFractionBeforeATake(t *testing.T) {
	s, clock := admissionService()
	admissionSlots(s, clock, 10*time.Second, 24)
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
	admissionSlots(s, clock, 10*time.Second+2*time.Millisecond, 72)
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
	clock.at += time.Millisecond
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, true)
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
}

// A drop of the slots drops what the session bucket holds above one second's refill at once, even
// when no read comes between the drop and a later take: 789 reads at 72 slots fall to 10.96 at one
// slot, and stay there when the replica covers 72 again at the same moment.
func TestAdmissionClampsAtADropEvenWhenNoReadObservesIt(t *testing.T) {
	s, clock := admissionService()
	admissionSlots(s, clock, 0, 72)
	admissionSlots(s, clock, time.Second, 1)
	admissionSlots(s, clock, time.Second, 72)
	for range 10 {
		takeAdmission(t, s, listenerwire.CatchupStoredReadSession, true)
	}
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
}

// A cutoff drops the slots as a release does: a full session bucket at 72 slots keeps one read past
// the cutoff of every slot, though a renewal acknowledged later covers them all again.
func TestAdmissionCutoffClampsBeforeALateRenewal(t *testing.T) {
	s, clock := admissionService()
	admissionSlots(s, clock, 0, 72)
	admissionSlots(s, clock, 16*time.Second, 72)
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, true)
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
}

// Each slot refills only until its own cutoff: from 14.9 s to 15.4 s, 48 slots refill 0.73 of a
// daemon read until 15 s, when 24 of them pass their cutoff, and the other 24 refill 1.47 until
// 15.4 s, so two daemon reads are admitted and a third refused.
func TestAdmissionUsesEachSlotsOwnCutoff(t *testing.T) {
	s, clock := admissionService()
	admissionSlots(s, clock, 0, 48)
	clock.at = 10 * time.Second
	s.slots.mu.Lock()
	s.slots.accountLocked(clock.at)
	for i := range 24 {
		s.slots.slots[i].acked = clock.at
	}
	s.slots.mu.Unlock()
	clock.at = 14*time.Second + 900*time.Millisecond
	for range 11 {
		takeAdmission(t, s, storedReadDaemon, true)
	}
	clock.at = 15*time.Second + 400*time.Millisecond
	takeAdmission(t, s, storedReadDaemon, true)
	takeAdmission(t, s, storedReadDaemon, true)
	takeAdmission(t, s, storedReadDaemon, false)
}

// A load observer is told of a cutoff at the time it fell, 15 s after the slot's last acknowledged
// write, and before the token that read the slots after it: of 48 slots taken at 0, the 24 renewed
// at 1 s still cover at 15.5 s, when a daemon read takes its token on them.
func TestALoadObserverSeesACutoffAtItsOwnTimeBeforeTheNextToken(t *testing.T) {
	s, clock := admissionService()
	events := observeLoad(s)
	admissionSlots(s, clock, 0, 48)
	clock.at = time.Second
	s.slots.mu.Lock()
	s.slots.accountLocked(clock.at)
	for i := 24; i < 48; i++ {
		s.slots.slots[i].acked = clock.at
	}
	s.slots.mu.Unlock()
	clock.at = 15*time.Second + 500*time.Millisecond
	takeAdmission(t, s, storedReadDaemon, true)
	want := []loadEvent{
		{held: 48, at: 0, order: 1},
		{held: 24, at: 15 * time.Second, order: 2},
		{token: true, held: 24, at: 15*time.Second + 500*time.Millisecond, order: 3},
	}
	if !slices.Equal(*events, want) {
		t.Fatalf("the load observer was told %+v, want %+v", *events, want)
	}
}

// A replica that reads and changes nothing still reports a cutoff when its slot loop wakes for it:
// at 14 s the loop waits 1 s, until the cutoff of 24 slots taken at 0, and woken late at 15.003 s
// it reports them gone at 15 s.
func TestAnIdleReplicasSlotLoopReportsACutoffAtItsOwnTime(t *testing.T) {
	s, clock := admissionService()
	events := observeLoad(s)
	admissionSlots(s, clock, 0, 24)
	clock.at = 14 * time.Second
	if wait := s.slots.turn(context.Background()); wait != time.Second {
		t.Fatalf("at 14 s the slot loop waits %s, want 1s, until the cutoff", wait)
	}
	clock.at = 15*time.Second + 3*time.Millisecond
	s.slots.turn(context.Background())
	want := []loadEvent{{held: 24, at: 0, order: 1}, {held: 0, at: 15 * time.Second, order: 2}}
	if !slices.Equal(*events, want) {
		t.Fatalf("the load observer was told %+v, want %+v", *events, want)
	}
}

// A clock that reads earlier than the buckets' time refills nothing, and reading the same time
// again refills nothing a second time.
func TestAdmissionClockRollbackMintsNoSecondRefill(t *testing.T) {
	s, clock := admissionService()
	admissionSlots(s, clock, 0, 24)
	clock.at = time.Second
	for range 263 {
		takeAdmission(t, s, listenerwire.CatchupStoredReadSession, true)
	}
	clock.at = time.Second / 2
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
	clock.at = time.Second
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
	clock.at += 4 * time.Millisecond
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, true)
}

// An in_flight refusal takes no token: of the 2.1 session reads 8 ms at 24 slots refills, one
// context's read and another context's are admitted beside a refused second read of the first.
func TestAnInFlightRefusalDoesNotSpendAnotherToken(t *testing.T) {
	s, clock := admissionService()
	admissionSlots(s, clock, 0, 24)
	clock.at = 8 * time.Millisecond
	release, refusal := s.admission.admit(listenerwire.CatchupStoredReadSession, "one.context")
	if refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := s.admission.admit(listenerwire.CatchupStoredReadSession, "one.context"); refusal == nil {
		t.Fatal("the same context was admitted twice in flight")
	}
	other, refusal := s.admission.admit(listenerwire.CatchupStoredReadSession, "other.context")
	if refusal != nil {
		t.Fatalf("an in-flight refusal spent the remaining token: %+v", refusal)
	}
	other()
	release()
	clock.at += 4 * time.Millisecond
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, true)
	takeAdmission(t, s, listenerwire.CatchupStoredReadSession, false)
}

// A stored read's own bounds rest on the context its caller gave, which serve keeps under the one
// joined to the stop: the caller's cancellation still ends them.
func TestAdmissionPreservesTheOriginalCallerCancellation(t *testing.T) {
	caller, cancel := context.WithCancel(context.Background())
	joined := context.WithValue(context.Background(), storedReadCallerContext{}, caller)
	work, end, _ := readBounds(storedReadCaller(joined), 30*time.Second, readsBound)
	defer end()
	cancel()
	if !errors.Is(work.Err(), context.Canceled) {
		t.Fatalf("the admitted read lost its caller's cancellation: %v", work.Err())
	}
}

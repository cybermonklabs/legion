package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// overHarness is newHarness over a queued claim whose issue has left the workflow for good
// (memStore.leaveWorkflow), its machine built from the row the store holds, as a daemon loads a
// claim: the row reads over, and so does the machine's claim.
func overHarness(t *testing.T) *harness {
	t.Helper()
	h := newBareHarness(t)
	c := queuedClaim()
	h.token = c.Token
	h.store.leaveWorkflow(c.Issue)
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(h.store.load(c.Token))
	if got := h.claim(); !ClaimOver(&got) {
		t.Fatalf("fixture: the claim of an issue out of the workflow reads %s, over %t; want it queued and over", got.State, got.Over)
	}
	return h
}

// A claim is over only queued with its row's over mark (ClaimOver): a mark memory holds beside
// any other state is one from before a launch, whose own write clears it, and a queued claim whose
// row is not marked is an ended claim of an issue still in the workflow. A failed claim is failed
// or over (FailedOrOver) whatever its mark, and a claim in any other state is neither.
func TestOnlyAQueuedClaimMarkedOverIsOver(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateReady,
		StateWorking, StateIdle, StateFailed} {
		for _, over := range []bool{false, true} {
			c := Claim{State: state, Over: over}
			if got, want := ClaimOver(&c), state == StateQueued && over; got != want {
				t.Errorf("ClaimOver of a %s claim marked over %t = %t, want %t", state, over, got, want)
			}
			if got, want := FailedOrOver(&c), state == StateFailed || state == StateQueued && over; got != want {
				t.Errorf("FailedOrOver of a %s claim marked over %t = %t, want %t", state, over, got, want)
			}
		}
	}
}

// A machine leaves the supervisor (Evict) only once its claim is over: queued with its row marked.
// A queued claim of an issue in the workflow stays, a queued claim of an issue out of it leaves,
// and the launch of that claim takes the mark its write leaves, which is not over, so the launched
// machine stays. Without the port no claim is over, so the second case fails; without the write's
// answer taken into memory (writeClaim) the launched claim keeps the mark from before its launch,
// and the third does.
func TestAMachineLeavesTheSupervisorOnlyOnceItsClaimIsOver(t *testing.T) {
	t.Parallel()
	t.Run("a queued claim of an issue in the workflow stays", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		if h.m.Evict() {
			t.Fatal("evicted the machine of a queued claim whose issue is in the workflow")
		}
	})
	t.Run("a queued claim of an issue out of the workflow leaves", func(t *testing.T) {
		t.Parallel()
		h := overHarness(t)
		if !h.m.Evict() {
			t.Fatal("the idle machine of a queued claim whose issue left the workflow was not evicted")
		}
	})
	t.Run("the launch of a claim that was over stays", func(t *testing.T) {
		t.Parallel()
		h := overHarness(t)
		h.launch()
		if c, stored := h.claim(), h.store.load(h.token); c.Over || stored.Over {
			t.Fatalf("the launched claim reads over %t and its row %t, want neither: the launch's write leaves the row unmarked", c.Over, stored.Over)
		}
		if h.m.Evict() {
			t.Fatal("evicted the machine of a launching claim")
		}
	})
}

// OverMoved, the daemon's word that a write of the claim's issue moved it into or out of the
// workflow for good, has the claim take the over mark its row holds (rereadOver), which the
// store's trigger moved with no write of the claim's. A queued claim whose issue left is over, and
// its machine leaves the supervisor once the decision ends with it idle (OnQuiescent); one whose
// issue came back is not over again, and stays. A running claim's row, which the move left
// unmarked, leaves the claim as it was. A read that fails leaves the mark memory holds, in either
// direction. The event writes nothing and moves no state.
//
// Without the port the event has no row and changes nothing, so the first two cases fail.
func TestOverMovedTakesTheMarkItsRowHolds(t *testing.T) {
	t.Parallel()
	t.Run("an issue that left the workflow makes its queued claim over", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		evicted := make(chan struct{}, 1)
		h.m.OnQuiescent(func(m *Machine) {
			if m.Evict() {
				evicted <- struct{}{}
			}
		})
		h.store.leaveWorkflow(h.claim().Issue)
		if c := h.claim(); c.Over || h.m.Evict() {
			t.Fatalf("before OverMoved the claim reads over %t, or its machine left: want neither, since no write of the claim's moved the mark", c.Over)
		}
		before := len(h.store.history())
		h.must(OverMoved{Claim: h.token})
		testwait.Receive(t, "the eviction once the OverMoved decision ended", evicted)
		if c := h.claim(); !c.Over || c.State != StateQueued {
			t.Fatalf("after OverMoved the claim is %s, over %t; want it queued and over", c.State, c.Over)
		}
		if got := len(h.store.history()); got != before {
			t.Errorf("OverMoved wrote %d claims, want none", got-before)
		}
	})
	t.Run("an issue that came back makes its claim live again", func(t *testing.T) {
		t.Parallel()
		h := overHarness(t)
		h.store.returnToWorkflow(h.claim().Issue)
		h.must(OverMoved{Claim: h.token})
		if c := h.claim(); c.Over {
			t.Fatal("after its issue came back and OverMoved, the claim still reads over")
		}
		if h.m.Evict() {
			t.Fatal("evicted the machine of a claim whose issue came back to the workflow")
		}
	})
	t.Run("a running claim's row is not marked", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.store.leaveWorkflow(h.claim().Issue)
		before := len(h.store.history())
		h.must(OverMoved{Claim: h.token})
		if c := h.claim(); c.Over || c.State != StateReady {
			t.Fatalf("after OverMoved the running claim is %s, over %t; want it ready and not over", c.State, c.Over)
		}
		if got := len(h.store.history()); got != before {
			t.Errorf("OverMoved wrote %d claims, want none", got-before)
		}
		if h.m.Evict() {
			t.Fatal("evicted the machine of a ready claim")
		}
	})
	t.Run("a failed read keeps the mark memory holds", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			build func(*testing.T) *harness
			move  func(*memStore, string)
			over  bool
		}{
			"an issue that left":      {newHarness, (*memStore).leaveWorkflow, false},
			"an issue that came back": {overHarness, (*memStore).returnToWorkflow, true},
		} {
			t.Run(name, func(t *testing.T) {
				h := tc.build(t)
				tc.move(h.store, h.claim().Issue)
				h.store.fail("ReadClaim", errBoom)
				h.must(OverMoved{Claim: h.token})
				if c := h.claim(); c.Over != tc.over {
					t.Fatalf("after a failed read the claim reads over %t, want the %t memory held", c.Over, tc.over)
				}
				if lines := h.logs.lines("the claim's over mark could not be read"); len(lines) != 1 {
					t.Errorf("the failed read logged %q, want one line saying the mark could not be read", lines)
				}
			})
		}
	})
}

// A claim write takes the over mark the store answers of the row it left (Store.PutClaim,
// writeClaim), as the store's putClaim reads it from the write's own statement, so a machine whose
// claim's session ends after its issue left the workflow is over, and leaves the supervisor, with
// no read and no OverMoved of its own. Each of the machine's claim writes takes it: the end's
// (PutClaim), a task's retirement (RetireDelivery) and a release of names (ReleaseHolds). A write
// that failed leaves the mark memory holds, and the repair that makes it later takes the mark it
// answers.
//
// Without the port the store answers no mark, so no case's machine leaves; without the answer
// taken on a path (writeClaim, ReleaseNames), or the retirement's copy of the mark it took
// (retirePendingWithCompletion), that path's claim keeps the mark from before its write.
func TestAClaimWriteTakesTheOverMarkTheStoreTells(t *testing.T) {
	t.Parallel()
	wantOver := func(t *testing.T, h *harness, what string) {
		t.Helper()
		if c, stored := h.claim(), h.store.load(h.token); !ClaimOver(&c) || !stored.Over {
			t.Fatalf("after %s the claim is %s, over %t, and its row over %t; want both over", what, c.State, c.Over, stored.Over)
		}
		if !h.m.Evict() {
			t.Fatalf("after %s the idle machine of a claim that is over was not evicted", what)
		}
	}
	t.Run("the end of a session after its issue left", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.store.leaveWorkflow(h.claim().Issue)
		// The daemon's word at the move: the row of a running claim is not marked.
		h.must(OverMoved{Claim: h.token})
		if c := h.claim(); c.Over {
			t.Fatal("the idle claim reads over before its session ended")
		}
		h.must(RequestEnd{Claim: h.token})
		h.wantState(StateQueued)
		wantOver(t, h, "the end")
	})
	t.Run("control: the end of a session of an issue in the workflow", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.ended()
		if c := h.claim(); c.Over {
			t.Fatal("the ended claim of an issue in the workflow reads over")
		}
		if h.m.Evict() {
			t.Fatal("evicted the machine of an ended claim whose issue is in the workflow")
		}
	})
	t.Run("an end whose write failed keeps the mark until its repair lands", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.store.leaveWorkflow(h.claim().Issue)
		h.store.fail("PutClaim", brokenConnection())
		if err := h.handle(RequestEnd{Claim: h.token}); err == nil {
			t.Fatal("the end whose write failed returned no error")
		}
		if c := h.claim(); c.State != StateQueued || c.Over {
			t.Fatalf("after the failed write the claim is %s, over %t; want it queued and not over", c.State, c.Over)
		}
		if h.m.Evict() {
			t.Fatal("evicted a machine that owes its write")
		}
		h.store.fail("PutClaim", nil)
		// The repair is made at the head of the claim's next decision.
		h.must(RequestEnd{Claim: h.token})
		wantOver(t, h, "the repair")
	})
	t.Run("the retirement of a task after its issue left", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		const run, entry = 5, 3
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "outbox:3", Phase: phase.Implementing,
			Generation: run, Entry: entry})
		if h.claim().Pending == nil {
			t.Fatal("fixture: the queued claim holds no task")
		}
		h.store.leaveWorkflow(h.claim().Issue)
		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, entry)
		h.settle(h.m)
		if err != nil || !retired {
			t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the task is still pending as %+v", p)
		}
		wantOver(t, h, "the retirement")
	})
	t.Run("a release of names after its issue left", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.store.fillHolds(h.token, 2)
		h.store.leaveWorkflow(h.claim().Issue)
		released, err := h.m.ReleaseNames(h.ctx)
		if err != nil || len(released.Freed) != 2 {
			t.Fatalf("the release = %+v, %v; want the 2 earlier names freed", released, err)
		}
		wantOver(t, h, "the release")
	})
	t.Run("a release whose write failed keeps the mark memory holds", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.store.fillHolds(h.token, 2)
		h.store.leaveWorkflow(h.claim().Issue)
		h.store.fail("PutClaim", brokenConnection())
		if released, err := h.m.ReleaseNames(h.ctx); err == nil {
			t.Fatalf("the release with its claim write failed = %+v, want the failure", released)
		}
		if c := h.claim(); c.Over {
			t.Fatal("the claim reads over after a release whose write failed")
		}
		if h.m.Evict() {
			t.Fatal("evicted the machine of a claim memory holds not over")
		}
	})
}

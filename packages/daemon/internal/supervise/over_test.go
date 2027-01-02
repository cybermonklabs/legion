package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wakepace"
)

func overHarness(t *testing.T, tune ...func(*Deps)) *harness {
	t.Helper()
	h := newBareHarness(t)
	for _, set := range tune {
		set(&h.deps)
	}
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

func TestOnlyAQueuedClaimMarkedOverIsOver(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateReady,
		StateWorking, StateIdle, StateFailed} {
		for _, over := range []bool{false, true} {
			c := Claim{State: state, Over: over}
			if got, want := ClaimOver(&c), state == StateQueued && over; got != want {
				t.Errorf("ClaimOver of a %s claim marked over %t = %t, want %t", state, over, got, want)
			}
		}
	}
}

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
	pacedOver := func(t *testing.T, start TaskStart) (*harness, <-chan func()) {
		t.Helper()
		due := make(chan func(), 2)
		h := newBareHarness(t)
		pacedDeps(wakeRate)(&h.deps)
		h.deps.TaskStartDue = func(_ Claim, passed func()) { due <- passed }
		c := queuedClaim()
		h.token = c.Token
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(h.store.load(c.Token))
		h.deps.WakePace.Pacer.Join(wakepace.Second)
		if err := h.m.StartTaskProcess(h.ctx, "", false, start, nil); !errors.Is(err, ErrTaskStartPaced) {
			t.Fatalf("the start behind another wake returned %v, want it paced", err)
		}
		h.store.leaveWorkflow(c.Issue)
		h.must(OverMoved{Claim: c.Token})
		return h, due
	}
	turn := func(t *testing.T, h *harness, due <-chan func()) func() {
		t.Helper()
		h.clock.Advance(wakeInterval + wakePart)
		passed := testwait.Receive(t, "the turn of the paced start to ask for its launch", due)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if h.m.Evict() {
			t.Fatal("evicted the machine of a start whose turn came and is not spent")
		}
		return passed
	}
	t.Run("a task start paced before the close lets its machine go at the close", func(t *testing.T) {
		t.Parallel()
		if h, _ := pacedOver(t, EndsWithIssue); !h.m.Evict() {
			t.Fatal("the machine of a worker whose issue closed stays for a start that never comes")
		}
	})
	t.Run("the issue's own retro paced before the close keeps its turn", func(t *testing.T) {
		t.Parallel()
		h, due := pacedOver(t, RetroOfIssue)
		if h.m.Evict() {
			t.Fatal("evicted the machine of a retro that waits its turn")
		}
		passed := turn(t, h, due)
		if err := h.m.StartTaskProcess(h.ctx, "", false, RetroAfterClose, nil); err != nil {
			t.Fatalf("the start whose turn came returned %v", err)
		}
		passed()
		if c := h.claim(); c.State != StateLaunching || c.Over || h.m.Evict() {
			t.Fatalf("the started claim is %s, over %t, or its machine went; want it launching", c.State, c.Over)
		}
	})
	t.Run("the issue's own retro lets its machine go once its turn started nothing", func(t *testing.T) {
		t.Parallel()
		h, due := pacedOver(t, RetroOfIssue)
		passed := turn(t, h, due)
		evicted := make(chan struct{}, 1)
		h.m.OnQuiescent(func(m *Machine) {
			if m.Evict() {
				evicted <- struct{}{}
			}
		})
		passed()
		testwait.Receive(t, "the machine to go at the end of the pass that its turn asked for", evicted)
	})
	t.Run("the end of an earlier turn's pass leaves a retro that waits for a later turn", func(t *testing.T) {
		t.Parallel()
		h, due := pacedOver(t, RetroOfIssue)
		passed := turn(t, h, due)
		refused := func(context.Context, uint64, string) error { return errBoom }
		if err := h.m.StartTaskProcess(h.ctx, "", false, RetroAfterClose, refused); !errors.Is(err, errBoom) {
			t.Fatalf("the start that its caller refused returned %v, want that refusal", err)
		}
		h.deps.WakePace.Pacer.Join(wakepace.Second)
		if err := h.m.StartTaskProcess(h.ctx, "", false, RetroAfterClose, nil); !errors.Is(err, ErrTaskStartPaced) {
			t.Fatalf("the next start behind another wake returned %v, want it paced", err)
		}
		passed()
		if c := h.claim(); !ClaimOver(&c) || h.m.Evict() {
			t.Fatalf("the retro's claim is %s, over %t, or its machine went; want it over and kept for its later turn", c.State, c.Over)
		}
		h.clock.Advance(wakeInterval + wakePart)
		turn(t, h, due)
		passed()
		if h.m.Evict() {
			t.Fatal("the end of the earlier turn's pass evicted the machine of a later turn that is not spent")
		}
	})
	t.Run("a task start after the close keeps its machine until it spends its paced turn", func(t *testing.T) {
		t.Parallel()
		due := make(chan func(), 1)
		h := overHarness(t, pacedDeps(wakeRate), func(d *Deps) { d.TaskStartDue = func(_ Claim, passed func()) { due <- passed } })
		h.deps.WakePace.Pacer.Join(wakepace.Second)
		start := func(start TaskStart) error { return h.m.StartTaskProcess(h.ctx, "", false, start, nil) }
		for _, refused := range []TaskStart{EndsWithIssue, RetroOfIssue} {
			if err := start(refused); err == nil || errors.Is(err, ErrTaskStartPaced) {
				t.Fatalf("a start that does not outlive the close returned %v, want its refusal", err)
			}
		}
		if err := start(RetroAfterClose); !errors.Is(err, ErrTaskStartPaced) {
			t.Fatalf("the start behind another wake returned %v, want it paced", err)
		}
		if h.m.Evict() {
			t.Fatal("evicted the machine of a start that waits its turn")
		}
		turn(t, h, due)
		if err := start(RetroAfterClose); err != nil {
			t.Fatalf("the start whose turn came returned %v", err)
		}
		if c := h.claim(); c.State != StateLaunching || c.Over {
			t.Fatalf("the started claim is %s, over %t; want it launching", c.State, c.Over)
		}
	})
}

func TestOnlyTheRetroAfterTheCloseLeavesTheSessionOfAnOverClaim(t *testing.T) {
	t.Parallel()
	for start, leaves := range map[TaskStart]bool{EndsWithIssue: false, RetroOfIssue: false, RetroAfterClose: true} {
		h := newBareHarness(t)
		c := queuedClaim()
		c.Session, c.Generation = session, 3
		c.Locator = &runtime.Locator{Claim: c.Token, Incarnation: "ended"}
		c.ProcessEnded = EndedProcess{At: h.clock.Now(), Generation: c.Generation, Incarnation: "ended"}
		h.token = c.Token
		h.store.leaveWorkflow(c.Issue)
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(h.store.load(c.Token))
		over := h.claim()
		if !ClaimOver(&over) {
			t.Fatalf("fixture: the claim of the closed issue is %s, over %t", over.State, over.Over)
		}
		err := h.m.EndIncompatibleTaskSession(h.ctx, over, start, over.Role, "the confirmed task uses another model")
		if after := h.claim(); (err == nil) != leaves || (after.Session == "") != leaves {
			t.Errorf("start %d left session %q with error %v, want the session left: %t", start, after.Session, err, leaves)
		}
	}
}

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
	t.Run("a failed read is the decision's error and leaves the claim not over", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			build func(*testing.T) *harness
			move  func(*memStore, string)
		}{
			"an issue that left":      {newHarness, (*memStore).leaveWorkflow},
			"an issue that came back": {func(t *testing.T) *harness { return overHarness(t) }, (*memStore).returnToWorkflow},
		} {
			t.Run(name, func(t *testing.T) {
				h := tc.build(t)
				tc.move(h.store, h.claim().Issue)
				h.store.fail("ReadClaim", errBoom)
				if err := h.handle(OverMoved{Claim: h.token}); !errors.Is(err, errBoom) {
					t.Fatalf("OverMoved over a failed read answered %v, want the read's failure", err)
				}
				if c := h.claim(); c.Over {
					t.Fatal("after a failed read the claim reads over, want it not over")
				}
				if h.m.Evict() {
					t.Fatal("evicted the machine of a claim whose over mark could not be read")
				}
			})
		}
	})
}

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

package supervise

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestViewAnswersWhileARelaunchWaitsInTheRuntime(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	gated := &gatedResume{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h.deps.Runtime = gated
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateIdle)
	dead := h.locator()

	died := make(chan error, 1)
	go func() {
		died <- h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
	}()
	select {
	case <-gated.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the relaunch never reached the runtime")
	}
	viewed := make(chan ClaimView, 1)
	go func() { viewed <- h.m.View() }()
	select {
	case c := <-viewed:
		if c.State != StateLaunching || c.Generation != 2 || c.Locator != nil {
			t.Errorf("while the relaunch waits View reports %s at generation %d with locator %+v, want launching at 2 with none",
				c.State, c.Generation, c.Locator)
		}
	case <-time.After(time.Second):
		t.Fatal("View waited on the relaunch in the runtime")
	}

	close(gated.release)
	if err := testwait.Receive(t, "the relaunch decision", died); err != nil {
		t.Fatalf("handle the death: %v", err)
	}
	if c := h.m.View(); c.State != StateLaunching || c.Generation != 2 || c.Locator == nil || *c.Locator == dead {
		t.Errorf("once the relaunch returns View reports %s at generation %d with locator %+v, want launching at 2 with the new process",
			c.State, c.Generation, c.Locator)
	}
}

func TestHoldsItsSessionAnswersWhileARelaunchWaitsInTheRuntime(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	gated := &gatedResume{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h.deps.Runtime = gated
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateIdle)
	if h.m.View().Session == "" {
		t.Fatal("the claim records no session, so its hold would be asked of nothing")
	}
	dead := h.locator()
	died := make(chan error, 1)
	go func() {
		died <- h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
	}()
	select {
	case <-gated.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the relaunch never reached the runtime")
	}
	for _, from := range []string{"the admitted session", "the store"} {
		if from == "the store" {
			h.m.admitted.Store(nil)
		}
		answered := make(chan error, 1)
		go func() { answered <- h.m.HoldsItsSession(h.ctx) }()
		select {
		case err := <-answered:
			if err != nil {
				t.Errorf("HoldsItsSession from %s answered %v, want nil: the claim holds its own session", from, err)
			}
		case <-time.After(time.Second):
			close(gated.release)
			t.Fatalf("HoldsItsSession from %s waited on the relaunch in the runtime", from)
		}
	}
	close(gated.release)
	if err := testwait.Receive(t, "the relaunch decision", died); err != nil {
		t.Fatalf("handle the death: %v", err)
	}
}

func TestReportReissueWaitsForTheSessionHeldAfterItsClaimWasRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before := h.m.Published()
	if before.Locator == nil || before.Session == "" || before.Generation == 0 {
		t.Fatalf("the delivery snapshot has no live worker: %+v", before)
	}

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	held := h.claim()
	if !held.HoldsSuspendedSession() || held.Session != before.Session || held.Generation != before.Generation {
		t.Fatalf("suspension did not retain the snapshotted session: %+v", held)
	}
	request := RequestDeliver{Claim: h.token, ID: "outbox:42", Row: 42, Task: "Resume the current work.", ResendEntry: true}
	if err := h.m.DeliverReportReissue(h.ctx, before.Issue, "another-session", before.Generation, request); err != nil {
		t.Fatalf("a request for another session should finish: %v", err)
	}
	if err := h.m.DeliverReportReissue(h.ctx, before.Issue, before.Session, before.Generation+1, request); err != nil {
		t.Fatalf("a request for another generation should finish: %v", err)
	}
	if err := h.m.DeliverReportReissue(h.ctx, before.Issue, before.Session, before.Generation, request); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("delivery to the exact manually held session = %v, want the outbox to keep the request", err)
	}
	if after := h.claim(); !after.HoldsSuspendedSession() || after.Pending != nil && after.Pending.ID == request.ID {
		t.Fatalf("the reissue delivered during the suspension: %+v", after)
	}
}

func TestViewSaysAProcessIsStoppingOnlyWhenItsClaimDoesNotRunAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reach    ClaimState
		stop     func(h *harness)
		stopping bool
	}{
		{name: "the operator's suspension", reach: StateIdle, stopping: true,
			stop: func(h *harness) { _ = h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}) }},
		{name: "the registration deadline's retirement and relaunch", reach: StateLaunching,
			stop: func(h *harness) { h.clock.Advance(deadline) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			gated := &gatedRuntime{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
			h.deps.Runtime = gated
			if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())
			h.reach(tc.reach)

			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				tc.stop(h)
			}()
			select {
			case <-gated.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the suspension never reached the runtime")
			}
			if v := h.m.View(); v.Stopping != tc.stopping {
				t.Errorf("while the runtime stops the process View says stopping %t, want %t", v.Stopping, tc.stopping)
			}
			close(gated.release)
			testwait.Receive(t, "the stop's decision", stopped)
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if h.m.View().Stopping {
				t.Error("once the decision returned View still says the process is stopping")
			}
		})
	}
}

func TestATurnsStartIsPublishedAsItIsWrittenWithTheTaskItCarries(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	reached := make(chan string, 2)
	held := &stepHeldStore{memStore: h.store, reached: reached, release: make(chan struct{})}
	h.deps.Store = held
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})

	held.armed.Store(true)
	var (
		started     error
		decided     = make(chan struct{})
		releaseOnce sync.Once
	)
	release := func() { releaseOnce.Do(func() { close(held.release) }) }
	t.Cleanup(func() {
		release()
		testwait.Receive(t, "the held turn start's decision", decided)
	})
	go func() {
		defer close(decided)
		started = h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
		reached <- "returned"
	}()
	if first := testwait.Receive(t, "the turn's start to write its step record", reached); first != "held" {
		t.Fatalf("the turn's start returned (%v) before it wrote its step record", started)
	}
	if stored := h.store.load(h.token); stored.State != StateWorking {
		t.Fatalf("the store holds the claim %s while the turn's step is written, want %s", stored.State, StateWorking)
	}
	if published := h.m.Published(); published.State != StateWorking {
		t.Fatalf("the claim is published %s while the store holds it %s, want it published as written", published.State, StateWorking)
	}
	release()
	testwait.Receive(t, "the held turn start's decision", decided)
	if started != nil {
		t.Fatalf("the turn's start: %v", started)
	}
	if c := h.m.View(); c.State != StateWorking {
		t.Fatalf("the claim reads %s once the turn's start ended, want %s", c.State, StateWorking)
	}
}

type stepHeldStore struct {
	*memStore
	armed   atomic.Bool
	reached chan<- string
	release chan struct{}
}

func (s *stepHeldStore) PutClaimStep(ctx context.Context, token claim.Token, step StepRecord) (bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.reached <- "held"
		<-s.release
	}
	return s.memStore.PutClaimStep(ctx, token, step)
}

func TestTheJointWriteOfAClaimAndItsTaskPublishesTheClaimTheStoreTakes(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})

	h.m.mu.Lock()
	h.m.claim.Locator, h.m.claim.SuspendedBy, h.m.claim.DeathCharged = nil, SuspendedByOperator, true
	err := h.m.putClaimAndPending(h.ctx)
	published := h.m.Published()
	h.m.mu.Unlock()
	if err != nil {
		t.Fatalf("the joint write of the claim and its task: %v", err)
	}
	stored := h.store.load(h.token)
	for _, held := range []struct {
		what             string
		published, store bool
	}{
		{"a suspension source", published.SuspendedBy != "", stored.SuspendedBy != ""},
		{"a death charged", published.DeathCharged, stored.DeathCharged},
	} {
		if held.store {
			t.Fatalf("the store holds %s for a ready claim recording no process: the write normalizes the claim it takes", held.what)
		}
		if held.published {
			t.Errorf("the claim is published holding %s where the store holds none: the publish is of the claim the write takes", held.what)
		}
	}
}

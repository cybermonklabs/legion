package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestADaemonSuspendOfAnIncarnationKeepsATreeArchitectsPhaseTaskAndAClaimsStopRetiresIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		ask             func(incarnation string) Event
		kept            bool
		stops, releases int
	}{
		{name: "the reconciler's suspend of the incarnation", ask: func(incarnation string) Event {
			return RequestEnd{Claim: rootToken, Incarnation: incarnation, Suspend: true, CutsTurn: true, Reason: "a suspend's lease ended"}
		}, kept: true, stops: 1},
		{name: "control: a claims stop", ask: func(string) Event {
			return RequestStop{Claim: rootToken, By: AskedByOperator}
		}, releases: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: rootToken, Task: "plan the tree", Phase: phase.Planning})
			h.wantPrompts(1)
			loc := h.locator()
			stops, releases := len(h.calls("Stop")), len(h.calls("Release"))

			h.must(tc.ask(loc.Incarnation))

			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			c := h.claim()
			if c.State != StateQueued || c.Locator != nil || c.Session != session {
				t.Fatalf("the root is %s with process %+v in session %q, want it queued with no process and its session kept",
					c.State, c.Locator, c.Session)
			}
			_, stored := h.store.delivery(rootToken)
			if (c.Pending != nil) != tc.kept || stored != tc.kept {
				t.Fatalf("the root's phase task is pending %+v, stored %t; want it kept %t", c.Pending, stored, tc.kept)
			}
			if got := len(h.calls("Stop")) - stops; got != tc.stops {
				t.Fatalf("the end stopped the process %d times, want %d", got, tc.stops)
			}
			if got := len(h.calls("Release")) - releases; got != tc.releases {
				t.Fatalf("the end released the process %d times, want %d", got, tc.releases)
			}
		})
	}
}

func TestADaemonEndNamingAnIncarnationTheClaimDoesNotRunEndsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		names func(running runtime.Locator) string
		ended bool
	}{
		{name: "another incarnation", names: func(runtime.Locator) string { return "9:9" }},
		{name: "control: the incarnation it runs", names: func(running runtime.Locator) string { return running.Incarnation }, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			h.reach(StateIdle)
			running := h.locator()
			stops := len(h.calls("Stop"))

			err := h.handle(RequestEnd{Claim: rootToken, Incarnation: tc.names(running), Suspend: true, CutsTurn: true})

			if tc.ended != (err == nil) || !tc.ended && !errors.Is(err, ErrNotThatIncarnation) {
				t.Fatalf("the end answered %v, want ended %t", err, tc.ended)
			}
			want, stopped := StateIdle, 0
			if tc.ended {
				want, stopped = StateQueued, 1
			}
			h.wantState(want)
			if got := len(h.calls("Stop")) - stops; got != stopped {
				t.Fatalf("the end stopped the process %d times, want %d", got, stopped)
			}
		})
	}
}

func TestAStopOfAHeldTreeArchitectKeepsItsPhaseTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held string
	}{
		{name: "held", held: "the upgrade holds it for an operator's resume"},
		{name: "control: not held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			restored := rootClaim()
			idle := fixture(StateIdle)
			restored.State, restored.Generation, restored.Locator = StateIdle, idle.Generation, idle.Locator
			restored.Locator.Claim = rootToken
			restored.Session, restored.SessionFile = session, sessionFile
			restored.Pending = &Delivery{ID: "outbox:30", Task: "plan the tree", Phase: phase.Planning,
				Generation: idle.Generation, Entry: 1, QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
			restored.Held = tc.held
			h := newBareHarness(t)
			h.token = rootToken
			if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, rootToken, *restored.Pending); err != nil {
				t.Fatal(err)
			}
			h.start(restored)

			h.must(RequestStop{Claim: rootToken, By: AskedByOperator})

			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			kept := tc.held != ""
			_, stored := h.store.delivery(rootToken)
			if c := h.claim(); (c.Pending != nil) != kept || stored != kept {
				t.Fatalf("after the stop the phase task is pending %+v, stored %t; want it kept %t", c.Pending, stored, kept)
			}
		})
	}
}

func TestAHeldTreeArchitectsEndKeepsItsPhaseTaskThroughARebuildAfterItsHoldIsConsumed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ask  func(incarnation string) Event
	}{
		{name: "an operator's claims stop", ask: func(string) Event { return RequestStop{Claim: rootToken, By: AskedByOperator} }},
		{name: "control: the reconciler's suspend", ask: func(incarnation string) Event {
			return RequestEnd{Claim: rootToken, Incarnation: incarnation, Suspend: true, CutsTurn: true, Reason: "a suspend's lease ended"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			restored := rootClaim()
			idle := fixture(StateIdle)
			restored.State, restored.Generation, restored.Locator = StateIdle, idle.Generation, idle.Locator
			restored.Locator.Claim = rootToken
			restored.Session, restored.SessionFile = session, sessionFile
			restored.Pending = &Delivery{ID: "outbox:30", Task: "plan the tree", Phase: phase.Planning,
				Generation: idle.Generation, Entry: 1, QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
			restored.Held = "operator"
			h := newBareHarness(t)
			h.token = rootToken
			if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, rootToken, *restored.Pending); err != nil {
				t.Fatal(err)
			}
			h.start(restored)

			h.must(tc.ask(restored.Locator.Incarnation))
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			ended := h.store.load(rootToken)
			_, storedAfterEnd := h.store.delivery(rootToken)
			consumed := ended
			consumed.Held = ""
			if _, err := h.store.PutClaim(h.ctx, consumed); err != nil {
				t.Fatal(err)
			}
			h.restart()
			h.must(MessageMarked{Claim: rootToken, At: h.clock.Now()})
			testwait.Returns(t, "the rebuilt machine's decisions in flight to end", h.m.Wait)

			_, storedAfterRebuild := h.store.delivery(rootToken)
			if !ended.EndKeptTask || !storedAfterEnd || !storedAfterRebuild {
				t.Fatalf("the held root's end stored EndKeptTask=%t; its phase task is kept after the end %t, and after its hold was consumed and the claim rebuilt %t; want all true",
					ended.EndKeptTask, storedAfterEnd, storedAfterRebuild)
			}
		})
	}
}

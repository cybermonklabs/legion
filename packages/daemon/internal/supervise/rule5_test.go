package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNumberIsGivenAtTheOfferToAPushRowThatMeetsATakeClaim(t *testing.T) {
	c := queuedClaim()
	c.TaskWritten = 4
	h := newTakeHarnessOf(t, c)
	h.manualTakes()
	const text = "the task queued before the plugin registered"
	h.must(RequestDeliver{Claim: h.token, Task: text, Origin: OriginSilence})
	if p := h.pending(); p.Number != 0 || len(h.taskValues().written()) != 0 {
		t.Fatalf("before registration: pending %+v, writes %v; want a push row and no value", p, h.taskValues().written())
	}

	h.reach(StateReady)

	// Ask for the expected number even if the offer did not publish it, so the
	// negative control observes not-owed instead of stopping at a missing value.
	value, ok := h.taskValues().value(h.token)
	if !ok {
		value = TaskValue{Number: 5, Epoch: testEpoch, Revision: 1}
	}
	if answer, err := h.takeValue(value); err != nil || answer.Outcome != TakeOutcomeAccepted || answer.Text != text {
		t.Fatalf("take of number %d = %+v, %v; want accepted with %q", value.Number, answer, err, text)
	}
	stored := h.store.load(h.token)
	if writes := h.taskValues().written(); len(writes) != 1 || writes[0].Number != 5 || stored.TaskWritten != 5 || stored.TaskWrittenRevision != value.revision() || stored.Pending == nil || stored.Pending.Number != 5 {
		t.Fatalf("stored written = %d at %+v, pending = %+v, bucket writes = %+v; want one write and a durable task 5", stored.TaskWritten, stored.TaskWrittenRevision, stored.Pending, writes)
	}
	wantAttr(t, h.records.of(valueWrittenLine)[0], "origin", OriginSilence)
	h.harness.wantPrompts(0)
}

func TestNumberIsNotGivenAtTheOfferWhileAPushSendIsInFlight(t *testing.T) {
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.PluginContract = testTakeContract - 1 })
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "a push already in flight"}); err != nil {
		t.Fatal(err)
	}
	id := testwait.Receive(t, "the push in flight", gated.entered)
	t.Cleanup(func() {
		select {
		case gated.release <- struct{}{}:
		default:
		}
	})
	// Model a compatible claim meeting this row while the old push protocol still owns it.
	h.m.mu.Lock()
	h.m.claim.PluginContract = testTakeContract
	h.m.mu.Unlock()
	check := func() {
		t.Helper()
		if err := h.m.Handle(h.ctx, IssueTurnEnded{Claim: h.token}); err != nil {
			t.Fatal(err)
		}
		if p := h.pending(); p.ID != id || p.Number != 0 || len(h.taskValues().written()) != 0 {
			t.Fatalf("pending %+v, bucket writes %v; want push %s unchanged", p, h.taskValues().written(), id)
		}
	}
	t.Run("send in flight", func(t *testing.T) { check() })
	gated.release <- struct{}{}
	h.settle(h.m)
	if len(h.outstanding()) != 1 {
		t.Fatal("the push was not acknowledged and waiting for a result")
	}
	t.Run("result outstanding", func(t *testing.T) { check() })
}

// takeBeforePushRegistration represents a new launch about to register with
// an older plugin, while it still holds the preceding launch's taken row.
func takeBeforePushRegistration(t *testing.T) *takeHarness {
	t.Helper()
	h := newBareTakeHarness(t)
	h.deps.PluginContract = testTakeContract - 1
	c := fixture(StateShimConnected)
	c.PluginContract = testTakeContract
	c.TaskWritten, c.TaskTaken, c.TaskTakeState = 7, 7, TakeAccepted
	c.TaskSeenRevision = TaskRevision{Epoch: testEpoch, Revision: 1}
	c.Pending = &Delivery{ID: "held-task", Task: "the task the previous launch held", Number: 7, QueuedAt: epoch,
		ConfirmedAt: epoch, TakenText: "already accepted", TurnStarted: true, TakeTold: Sentences{Ended: true}}
	h.restore(c)
	h.conns.Register(h.token, h.conn)
	return h
}

func TestATakeRowRelaunchedOntoAPluginThatTakesNoTaskIsAPushRowAgain(t *testing.T) {
	h := takeBeforePushRegistration(t)
	text := h.pending().Task

	h.register()

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		p := c.Pending
		if p == nil || p.ID != "held-task" || p.Number != 0 || !p.ConfirmedAt.IsZero() || p.TakenText != "" || p.TurnStarted || p.TakeTold != (Sentences{}) {
			t.Fatalf("after register: pending %+v; want the same task without take fields", p)
		}
		if c.TaskWritten != 7 || c.TaskSeenRevision != (TaskRevision{}) || c.TaskTakeState != "" {
			t.Fatalf("after register: last number %d, seen %+v, take %q; want the number watermark kept and the worker's seen and take state cleared", c.TaskWritten, c.TaskSeenRevision, c.TaskTakeState)
		}
	}
	if _, held := h.taskValues().value(h.token); held || len(h.taskValues().deleted()) != 1 {
		t.Fatalf("after register: value held = %t, deletes = %v; want one delete", held, h.taskValues().deleted())
	}

	h.ready()
	if got := h.harness.wantPrompts(1)[0]; got.DeliveryID != "held-task" || !strings.HasSuffix(got.Message, text) {
		t.Fatalf("ready sent %+v; want the original task on the push path", got)
	}
}

func TestFlipBackToPushRetriesARefusedBucketDelete(t *testing.T) {
	h := takeBeforePushRegistration(t)
	h.taskValues().fail("Delete", errBoom)
	h.register()
	if h.pending().Number != 0 {
		t.Fatal("a refused bucket delete prevented durable conversion")
	}
	if _, held := h.taskValues().value(h.token); !held {
		t.Fatal("the refused delete removed the value")
	}
	h.taskValues().fail("Delete", nil)

	h.ready()

	h.harness.wantPrompts(1)
	if _, held := h.taskValues().value(h.token); held || len(h.taskValues().deleted()) != 1 {
		t.Fatalf("after ready: value held = %t, deletes = %v; want the refused delete retried", held, h.taskValues().deleted())
	}
}

func TestNothingIsNumberedOrWrittenAtZero(t *testing.T) {
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.TaskTakeContract = 0 })
	h.reach(StateRegistered)
	h.must(RequestDeliver{Claim: h.token, Task: "push at zero"})
	h.ready()
	h.harness.wantPrompts(1)
	stored := h.store.load(h.token)
	if stored.Pending == nil || stored.Pending.Number != 0 || stored.TaskWritten != 0 || len(h.taskValues().written()) != 0 || len(h.taskValues().deleted()) != 0 {
		t.Fatalf("stored number %d in %+v, writes %v, deletes %v; want an unnumbered push and no bucket activity", stored.TaskWritten, stored.Pending, h.taskValues().written(), h.taskValues().deleted())
	}
}

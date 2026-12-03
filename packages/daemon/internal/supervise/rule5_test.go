package supervise

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAPushRowThatMeetsATakeClaimStaysOnThePushPath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state ClaimState
		offer func(*takeHarness)
	}{
		{"ready", StateRegistered, func(h *takeHarness) { h.ready() }},
		{"hello", StateIdle, func(h *takeHarness) { h.connect() }},
		{"sweep", StateIdle, func(h *takeHarness) { h.observe(runtime.Alive) }},
		{"refuse behind pending", StateIdle, func(h *takeHarness) {
			h.t.Helper()
			err := h.handle(RequestDeliver{Claim: h.token, ID: "next-task", Task: "a task behind the push row"})
			if !errors.Is(err, ErrDeliveryPending) {
				h.t.Fatalf("queue behind pending returned %v, want ErrDeliveryPending", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareTakeHarness(t)
			h.manualTakes()
			c := fixture(tc.state)
			c.PluginContract = testTakeContract - 1
			h.restore(c)
			h.m.mu.Lock()
			h.m.claim.PluginContract = testTakeContract
			h.m.mu.Unlock()

			h.conns.Register(h.token, h.conn)
			tc.offer(h)

			for _, got := range []Claim{h.claim(), h.store.load(h.token)} {
				if p := got.Pending; p == nil || p.Number != 0 || p.ID != c.Pending.ID || got.TaskWritten != 0 {
					t.Fatalf("pending = %+v, task written = %d; want unnumbered row %q and no task written", p, got.TaskWritten, c.Pending.ID)
				}
			}
			if value, held := h.taskValues().value(h.token); held || len(h.taskValues().written()) != 0 {
				t.Fatalf("bucket value = %+v, held = %t, writes = %v; want no task value or writes", value, held, h.taskValues().written())
			}
			if got := h.harness.wantPrompts(1)[0]; got.DeliveryID != c.Pending.ID || !strings.HasSuffix(got.Message, c.Pending.Task) {
				t.Fatalf("prompt = %+v; want the original task sent under %q", got, c.Pending.ID)
			}
		})
	}
}

func queueBeforePluginRegisters(t *testing.T, pluginContract int, id, text string) (*takeHarness, uint64) {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.PluginContract = pluginContract })
	h.must(RequestDeliver{Claim: h.token, ID: id, Task: text})

	p := h.pending()
	stored := h.store.load(h.token)
	if p.Number == 0 || stored.Pending == nil || stored.Pending.Number != p.Number || stored.TaskWritten != p.Number {
		t.Fatalf("before register: pending number = %d, stored pending = %+v, task written = %d; want the same nonzero number", p.Number, stored.Pending, stored.TaskWritten)
	}
	if value, held := h.taskValues().value(h.token); !held || value.Number != p.Number {
		t.Fatalf("before register: bucket value = %+v, held = %t; want task %d", value, held, p.Number)
	}
	return h, p.Number
}

func TestANumberGivenBeforeRegistrationCanBeTaken(t *testing.T) {
	const id, text = "first-task", "the task queued before launch"
	h, number := queueBeforePluginRegisters(t, testTakeContract, id, text)

	h.reach(StateReady)

	if got := h.wantPrompts(1)[0]; got.Number != number || got.DeliveryID != id || !strings.HasSuffix(got.Message, text) {
		t.Fatalf("accepted take = %+v; want task %q under number %d", got, id, number)
	}
	h.harness.wantPrompts(0)
}

func TestANumberGivenBeforeRegistrationBecomesAPushRowForAnOldPlugin(t *testing.T) {
	const id, text = "first-task", "the task queued before launch"
	h, number := queueBeforePluginRegisters(t, testTakeContract-1, id, text)

	h.reach(StateRegistered)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		p := c.Pending
		if p == nil || p.ID != id || p.Number != 0 || !p.ConfirmedAt.IsZero() || p.TakenText != "" || p.TurnStarted || p.TakeTold != (Sentences{}) {
			t.Fatalf("after register: pending = %+v; want the same task without take fields", p)
		}
		if c.TaskWritten != number || c.TaskTakeState != "" || c.TaskSeenRevision != (TaskRevision{}) {
			t.Fatalf("after register: task written = %d, take state = %q, seen = %+v; want watermark %d and cleared take state", c.TaskWritten, c.TaskTakeState, c.TaskSeenRevision, number)
		}
	}
	if _, held := h.taskValues().value(h.token); held || len(h.taskValues().deleted()) != 1 {
		t.Fatalf("after register: value held = %t, deletes = %v; want one delete", held, h.taskValues().deleted())
	}
	h.harness.wantPrompts(0)

	h.ready()

	if got := h.harness.wantPrompts(1)[0]; got.DeliveryID != id || !strings.HasSuffix(got.Message, text) {
		t.Fatalf("prompt = %+v; want the original task sent under %q", got, id)
	}
	h.wantPrompts(0)
}

func TestAPluginRegisteredWithoutAContractGetsAPushRow(t *testing.T) {
	const id, text = "new-task", "the task queued after registration"
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) {
		d.NoPluginInstall = func(Claim) bool { return true }
	})
	h.reach(StateShimConnected)
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile})
	h.ready()
	h.wantState(StateReady)
	if got := h.claim().PluginContract; got != 0 {
		t.Fatalf("registered plugin contract = %d; want zero", got)
	}

	h.must(RequestDeliver{Claim: h.token, ID: id, Task: text})

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.ID != id || p.Number != 0 || c.TaskWritten != 0 {
			t.Fatalf("pending = %+v, task written = %d; want unnumbered row %q and no task written", p, c.TaskWritten, id)
		}
	}
	if got := h.harness.wantPrompts(1)[0]; got.DeliveryID != id || !strings.HasSuffix(got.Message, text) {
		t.Fatalf("prompt = %+v; want task %q sent under %q", got, text, id)
	}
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

package supervise

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestARefusalLandingWhileTheClaimRelaunchesClearsTheMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		expires int
		end     func(h *harness)
		before  Budgets
	}{
		{name: "the process dies after the wait runs out", expires: 1, end: func(h *harness) { h.observe(runtime.Gone) },
			before: Budgets{LaunchFailures: 1, Deaths: 1, PromptFailures: 1}},
		{name: "the third expiry retires and relaunches", expires: 3, before: Budgets{PromptRetires: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			var marking fake.Prompt
			for i := 0; i < tc.expires; i++ {
				base := len(h.prompts())
				if i == 0 {
					h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
				} else {
					h.observe(runtime.Alive)
				}
				marking = h.wantPrompts(base + 1)[base]
				h.advance(2 * testRPC)
			}
			if tc.end != nil {
				tc.end(h)
			}
			if state := h.state(); state != StateLaunching {
				t.Fatalf("after the process ended the claim is %s, want launching", state)
			}
			if p := h.pending(); p.DeliveredAt.IsZero() {
				t.Fatalf("pending before the refusal = %+v, want the given-up prompt's mark standing", p)
			}
			if got := h.claim().Budgets; got != tc.before {
				t.Fatalf("budgets before the refusal = %+v, want %+v", got, tc.before)
			}

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: marking.DeliveryID, Error: "the model provider refused the request"})
			after := tc.before
			after.PromptFailures = 0
			h.wantBudgets(after)
			if stored := h.store.load(testToken).Budgets; stored != after {
				t.Fatalf("stored budgets after the refusal = %+v, want %+v: the answer ends the run of silent prompt failures", stored, after)
			}
			h.conn.FailPrompt(errBoom)
			h.reach(StateReady)

			if p := h.pending(); !p.DeliveredAt.IsZero() {
				t.Fatalf("pending after the relaunch's lost send = %+v, want the given-up prompt's mark gone", p)
			}
			if run := h.claim().ServingRun(); run != 0 {
				t.Fatalf("the claim serves run %d, want none: nobody read the task", run)
			}
		})
	}
}

func TestAfterARestartTheMarkingPromptsRefusalStillClearsTheMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)
	if p := h.pending(); p.DeliveredAt.IsZero() || p.ID != first.DeliveryID {
		t.Fatalf("pending after the wait ran out = %+v, want it marked under its id %s", p, first.DeliveryID)
	}

	h.restart()
	replacement := fake.NewConn()
	h.conns.Register(testToken, replacement)
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request", Replayed: true,
		ConnSequence: replacement.Sequence()})

	if p := h.pending(); !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the refusal on the restarted daemon = %+v, want its read mark gone", p)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("the claim serves run %d, want none: nobody read the task", run)
	}
}

func TestAReplayedRefusalOnlyClearsTheMarkItsPromptSet(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]

	h.restart()
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the re-send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID,
		Error: busyWords, Outcome: runtime.OutcomeAgentBusy, Replayed: true,
		ConnSequence: gated.Sequence()}); err != nil {
		t.Fatal(err)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if sent := gated.Prompts(); len(sent) != 1 || sent[0].DeliveryID != first.DeliveryID {
		t.Fatalf("prompts after the restart = %+v, want the one re-send of %s", sent, first.DeliveryID)
	}
	if p := h.pending(); p.ID != first.DeliveryID || p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the re-send was acknowledged = %+v, want it marked by the re-send", p)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the task's 7", run)
	}
}

func TestAReplayedCopyOfAnAnsweredRefusalChargesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.conn.FailPrompt(errBoom)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.conn.RefusePrompt("the model provider refused the request")
	h.observe(runtime.Alive)
	if second := h.wantPrompts(2)[1]; second.DeliveryID != first.DeliveryID {
		t.Fatalf("the re-send went under %s, want the lost send's %s", second.DeliveryID, first.DeliveryID)
	}
	charged := h.claim().Budgets

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request", Replayed: true,
		ConnSequence: h.conn.Sequence()})

	if got := h.claim().Budgets; got != charged {
		t.Fatalf("budgets after the replayed copy = %+v, want %+v: one refusal is one charge", got, charged)
	}
}

func TestAReplayedRefusalTakesBackATaskAForeignTurnConfirmed(t *testing.T) {
	t.Parallel()
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	for _, tc := range []struct {
		name    string
		confirm func(t *testing.T, h *harness) (string, *fake.Conn)
	}{
		{name: "acknowledged, then a foreign turn starts", confirm: func(t *testing.T, h *harness) (string, *fake.Conn) {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			id := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamTurnStart{Claim: testToken})
			return id, reconnect(h, false)
		}},
		{name: "acknowledged, a foreign turn starts, and the daemon restarts in it", confirm: func(t *testing.T, h *harness) (string, *fake.Conn) {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			id := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamTurnStart{Claim: testToken})
			h.restart()
			return id, reconnect(h, true)
		}},
		{name: "a foreign turn starts before the acknowledgement", confirm: func(t *testing.T, h *harness) (string, *fake.Conn) {
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			id := waitFor(t, "the send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				t.Fatal(err)
			}
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			go func() {
				for range gated.entered {
					gated.release <- struct{}{}
				}
			}()
			return id, reconnect(h, true)
		}},
		{name: "a restart's ask finds a foreign turn running", confirm: func(t *testing.T, h *harness) (string, *fake.Conn) {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			id := h.wantPrompts(1)[0].DeliveryID
			h.restart()
			return id, reconnect(h, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			id, conn := tc.confirm(t, h)
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatalf("pending before the refusal = %+v, want it confirmed by the foreign turn", p)
			}
			charged := h.claim().Budgets
			sent := len(conn.Prompts())

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: id, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: conn.Sequence()})
			if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending after the replayed refusal = %+v, want it taken back unread", p)
			}
			conn.SetStreaming(false)
			h.must(StreamTurnEnd{Claim: testToken})
			wantTurnLine(t, h, endedLine, h.generation(), "")

			if c := h.claim(); c.Pending == nil || c.ServingGeneration != 0 || c.Budgets != charged {
				t.Fatalf("after the foreign turn: pending %+v serving %d budgets %+v, want the task kept, no run served, nothing charged",
					c.Pending, c.ServingGeneration, c.Budgets)
			}
			testwait.Eventually(t, "the task to be sent again", func() bool { return len(conn.Prompts()) > sent })
		})
	}
}

func TestARefusalOfATaskRetiredUnderItHasNothingToDo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		unawaited bool
		hold      func(h *harness, failure error) string
	}{
		{name: "suspended", hold: func(h *harness, failure error) string {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			id := h.pending().ID
			h.store.fail("RetireDelivery", failure)
			_ = h.handle(RequestEnd{Claim: testToken})
			return id
		}},
		{name: "suspended, replayed", unawaited: true, hold: func(h *harness, failure error) string {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			id := h.pending().ID
			h.store.fail("RetireDelivery", failure)
			_ = h.handle(RequestEnd{Claim: testToken})
			return id
		}},
		{name: "idle", hold: func(h *harness, failure error) string {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			id := h.pending().ID
			h.must(StreamTurnStart{Claim: testToken})
			h.store.fail("RetireDelivery", failure)
			_ = h.handle(StreamTurnEnd{Claim: testToken})
			return id
		}},
	} {
		for _, failure := range claimWriteFailures() {
			t.Run(tc.name+", "+failure.name, func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateReady)
				id := tc.hold(h, failure.err)
				if held := h.claim().Pending != nil; held == failure.owed {
					t.Fatalf("the failed retire left a task held = %t, want %t: a refused retire leaves the task as the row holds it, an owed one retires it in memory and owes the write",
						held, !failure.owed)
				}
				h.store.fail("RetireDelivery", nil)
				if !failure.owed {
					h.advance(testProbe)
				}

				h.must(StreamLateRefusal{Claim: testToken, DeliveryID: id, Error: "the model provider refused the request", Replayed: tc.unawaited})

				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after the refusal = %+v, want the task retired", p)
				}
				if d, stored := h.store.delivery(testToken); stored {
					t.Fatalf("the row still holds delivery %+v after the refusal's decision, want the retirement made", d)
				}
			})
		}
	}
}

func TestAReplayedRefusalWhileTheSendIsInFlightLeavesTheConfirmedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, h *harness) (*gatedConn, string)
	}{
		{name: "the restart's re-send of the prompt that set the mark", start: func(t *testing.T, h *harness) (*gatedConn, string) {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0].DeliveryID
			h.restart()
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: h.generation()}); err != nil {
				t.Fatal(err)
			}
			return gated, first
		}},
		{name: "the sweep's re-send after the wait for the turn ran out, the first prompt's mark kept", start: func(t *testing.T, h *harness) (*gatedConn, string) {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0].DeliveryID
			h.advance(2 * testRPC)
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
				t.Fatal(err)
			}
			return gated, first
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			gated, marking := tc.start(t, h)
			resent := waitFor(t, "the re-send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				t.Fatal(err)
			}
			marked := h.prompts()[0].SendID
			if p := h.pending(); p.ID != resent || p.ConfirmedAt.IsZero() || p.MarkedBy != marked {
				t.Fatalf("pending once the turn started = %+v, want %s confirmed under the mark of %s's send %s", p, resent, marking, marked)
			}

			if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: resent, Error: "Agent is busy", Replayed: true,
				ConnSequence: gated.Sequence(), SendID: marked}); err != nil {
				t.Fatal(err)
			}

			p := h.pending()
			if p.ID != resent || p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the replayed refusal = %+v, want %s still confirmed by the turn working it", p, resent)
			}
			if !p.DeliveredAt.IsZero() || p.MarkedBy != "" {
				t.Fatalf("pending after the replayed refusal = %+v, want %s's mark cleared: the refusal names the prompt that set it", p, marking)
			}
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		})
	}
}

func TestAReplayedRefusalLeavesTheReSendUnderItsIdUnanswered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID
	h.restart()
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	handle := func(ev Event) {
		t.Helper()
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	handle(StreamHello{Claim: testToken, Generation: h.generation()})
	if resent := testwait.Receive(t, "the re-send", gated.entered); resent != first {
		t.Fatalf("the restart re-sent %s, want %s, the id the earlier prompt was acknowledged under: this test proves nothing", resent, first)
	}
	handle(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ID != first || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending once the turn started = %+v, want %s confirmed by it: this test proves nothing", p, first)
	}

	handle(StreamLateRefusal{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: gated.Sequence()})
	handle(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending == nil || c.Pending.ID != first || c.ServingGeneration == 7 {
		t.Fatalf("after the turn's end, read before the re-send's acknowledgement: pending %+v serving %d, want %s kept for the re-send's answer: the replayed refusal answered the earlier connection's prompt", c.Pending, c.ServingGeneration, first)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if outstanding := h.outstanding(); !slices.Contains(outstanding, first) {
		t.Fatalf("after the re-send's acknowledgement the prompts waiting on a result are %v, want %s: the acknowledgement is the re-send's", outstanding, first)
	}
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the re-send's result: pending %+v serving %d, want the task settled, run 7 served", c.Pending, c.ServingGeneration)
	}
}

func TestAReplayedRefusalLeavesATaskThisConnectionReSent(t *testing.T) {
	t.Parallel()
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	for _, ack := range []string{
		"before the turn starts", "between the start and the refusal", "after the refusal",
		"after another connection's hello and the refusal",
	} {
		t.Run("the re-send acknowledged "+ack, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.conn.FailPrompt(errBoom)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			d := h.pending().ID
			h.conn.FailPrompt(nil)
			charged := h.claim().Budgets

			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: h.generation()}); err != nil {
				t.Fatal(err)
			}
			if got := waitFor(t, "the re-send", gated.entered); got != d {
				t.Fatalf("re-sent %s, want %s", got, d)
			}
			acknowledge := func() {
				gated.release <- struct{}{}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			}
			replay := func(ev Event) {
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("%T: %v", ev, err)
				}
			}
			if ack == "before the turn starts" {
				acknowledge()
			}
			replay(StreamTurnStart{Claim: testToken})
			if ack == "between the start and the refusal" {
				acknowledge()
			}
			if ack == "after another connection's hello and the refusal" {
				replay(StreamHello{Claim: testToken, Generation: h.generation()})
			}
			replay(StreamLateRefusal{Claim: testToken, DeliveryID: d, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: gated.Sequence()})
			if strings.HasPrefix(ack, "after") {
				acknowledge()
			}

			gated.Conn.FailPrompt(busyRefusal())
			go func() {
				for range gated.entered {
					gated.release <- struct{}{}
				}
			}()
			h.must(StreamTurnEnd{Claim: testToken})
			h.must(StreamTurnStart{Claim: testToken})
			if run := h.claim().ServingRun(); run != 7 {
				t.Fatalf("while the task's own turn runs, the claim serves run %d, want 7", run)
			}
			h.must(StreamTurnEnd{Claim: testToken})

			if prompts := gated.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != d {
				t.Fatalf("prompts after the reconnect = %+v, want only the re-send of %s", prompts, d)
			}
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.Budgets != charged {
				t.Fatalf("after the task's turn: pending %+v serving %d budgets %+v, want run 7 served and nothing charged",
					c.Pending, c.ServingGeneration, c.Budgets)
			}
		})
	}
}

func TestALateAcknowledgementOfATaskWhoseTurnRanWaitsForItsResult(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send", gated.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if p := h.claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the turn's end the claim holds %+v, want %s confirmed and held while its send is in flight", p, id)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.claim().Pending; p == nil || p.ID != id {
		t.Fatalf("after the late acknowledgement the claim holds %+v, want %s held for its prompt's result", p, id)
	}
	charged := h.claim().Budgets
	h.advance(2 * testRPC)
	if got := h.claim().Budgets; got != charged {
		t.Fatalf("the claim's budgets are %+v after the wait, want %+v: the prompt's turn ran", got, charged)
	}

	h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true})

	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want run 7 served", c.Pending, c.ServingGeneration)
	}
	go func() {
		for range gated.entered {
			gated.release <- struct{}{}
		}
	}()
	h.must(RequestDeliver{Claim: testToken, Task: "the next task", Generation: 8})
	if prompts := gated.Prompts(); len(prompts) != 2 || prompts[1].Message != "the next task" {
		t.Fatalf("the prompts are %+v, want the task once and then the next task", prompts)
	}
}

func TestALateAcknowledgementOfARetiredTaskRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, failure := range claimWriteFailures() {
		t.Run(failure.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			id := waitFor(t, "the send", gated.entered)
			for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			h.store.fail("RetireDelivery", failure.err)
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true}); !errors.Is(err, failure.err) {
				t.Fatalf("the result's retire = %v, want it to fail with the store's error", err)
			}
			h.store.fail("RetireDelivery", nil)
			if !failure.owed {
				h.clock.Advance(testProbe)
			}
			if held := h.claim().Pending != nil; held == failure.owed {
				t.Fatalf("the failed retire left a task held = %t, want %t: a refused retire leaves the task as the row holds it, an owed one retires it in memory and owes the write",
					held, !failure.owed)
			}

			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("the late acknowledgement panicked: %v", r)
					}
				}()
				if err := h.m.Handle(h.ctx, PromptAcked{Claim: testToken, Generation: h.generation(), DeliveryID: id}); err != nil {
					t.Fatalf("the late acknowledgement: %v", err)
				}
			}()
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
				t.Fatalf("after the late acknowledgement: pending %+v serving %d, want run 7 served", c.Pending, c.ServingGeneration)
			}
			if d, stored := h.store.delivery(testToken); stored {
				t.Fatalf("the row still holds delivery %+v after the acknowledgement's decision, want the retirement made", d)
			}
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		})
	}
}

func TestAReplayedRefusalOfTheAcknowledgedPromptChargesNothingPastItsWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		refusal   string
		outcome   runtime.Outcome
		streaming bool
		send      func(acked string) string
		stands    bool
		charged   int
		counted   int
	}{
		{name: "the agent refused the work", refusal: "the model provider refused the request", outcome: runtime.OutcomePromptRefused,
			counted: 1},
		{name: "the agent is in a turn of its own", refusal: busyWords, outcome: runtime.OutcomeAgentBusy},
		{name: "the agent is in a turn of its own, its refusal carrying no code and the agent streaming when asked",
			refusal: busyWords, outcome: runtime.OutcomeUnrecognised, streaming: true},
		{name: "the refusal names another send of the task, so the acknowledged prompt's wait stands",
			refusal: "the model provider refused the request", outcome: runtime.OutcomePromptRefused,
			send: func(string) string { return "another send of the task" }, stands: true, charged: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0]
			d, send := first.DeliveryID, first.SendID
			if tc.send != nil {
				send = tc.send(send)
			}
			charged := h.claim().Budgets
			replacement := reconnect(h, false)
			if prompts := replacement.Prompts(); len(prompts) != 0 {
				t.Fatalf("the hello re-sent %+v, want the armed turn wait to hold it", prompts)
			}
			replacement.SetStreaming(tc.streaming)

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: d, SendID: send, Error: tc.refusal, Outcome: tc.outcome, Replayed: true,
				ConnSequence: replacement.Sequence()})
			if p := h.pending(); p.ID != d || p.DeliveredAt.IsZero() != !tc.stands || h.claim().Budgets != charged {
				t.Fatalf("after the replayed refusal: pending %+v budgets %+v, want %s kept, its mark standing %t, nothing charged",
					p, h.claim().Budgets, d, tc.stands)
			}
			h.advance(2 * testRPC)
			if got := h.claim().Budgets.PromptFailures; got != charged.PromptFailures+tc.charged {
				t.Fatalf("after the turn wait: %d prompt failures, want %d", got, charged.PromptFailures+tc.charged)
			}
			if p := h.pending(); p.AnsweredFailures != tc.counted {
				t.Fatalf("after the turn wait the task counts %d answered failures, want %d", p.AnsweredFailures, tc.counted)
			}
		})
	}
}

func TestAReplayedRefusalOfAnotherDeliveryLeavesAConfirmedTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	h.wantPrompts(1)
	h.restart()
	replacement := reconnect(h, true)
	before := h.pending()
	if before.ConfirmedAt.IsZero() {
		t.Fatalf("pending before the refusal = %+v, want it confirmed by the running turn", before)
	}

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: "delivery-elsewhere", Error: "refused", Replayed: true, ConnSequence: replacement.Sequence()})
	if p := h.pending(); p.ID != before.ID || !p.ConfirmedAt.Equal(before.ConfirmedAt) || !p.DeliveredAt.Equal(before.DeliveredAt) {
		t.Fatalf("pending after the refusal = %+v, want it untouched: %+v", p, before)
	}
}

func TestAReplayedRefusalLeavesATaskItsConnectionSentBeforeItsHello(t *testing.T) {
	t.Parallel()
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	for _, restart := range []bool{false, true} {
		name := "a live daemon"
		if restart {
			name = "a restarted daemon"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			if restart {
				h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			} else {
				h.conn.FailPrompt(errBoom)
				h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
				h.conn.FailPrompt(nil)
			}
			d := h.pending().ID
			if restart {
				h.restart()
			}
			charged := h.claim().Budgets

			replacement := newGatedConn()
			h.conns.Register(testToken, replacement)
			handle := func(ev Event) {
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("%T: %v", ev, err)
				}
			}
			handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
			if got := waitFor(t, "the sweep's send", replacement.entered); got != d {
				t.Fatalf("the sweep sent %s, want %s", got, d)
			}
			handle(StreamHello{Claim: testToken, Generation: h.generation()})
			handle(StreamTurnStart{Claim: testToken})
			replacement.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			handle(StreamLateRefusal{Claim: testToken, DeliveryID: d, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: replacement.Sequence()})

			replacement.Conn.FailPrompt(busyRefusal())
			go func() {
				for range replacement.entered {
					replacement.release <- struct{}{}
				}
			}()
			h.must(StreamTurnEnd{Claim: testToken})
			h.must(StreamTurnStart{Claim: testToken})
			if run := h.claim().ServingRun(); run != 7 {
				t.Fatalf("while the task's own turn runs, the claim serves run %d, want 7", run)
			}
			h.must(StreamTurnEnd{Claim: testToken})
			if prompts := replacement.Prompts(); len(prompts) != 1 {
				t.Fatalf("prompts through the replacement = %+v, want only the sweep's send", prompts)
			}
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.Budgets != charged {
				t.Fatalf("after the task's turn: pending %+v serving %d budgets %+v, want run 7 served and nothing charged",
					c.Pending, c.ServingGeneration, c.Budgets)
			}
		})
	}
}

func reconnect(h *harness, streaming bool) *fake.Conn {
	h.t.Helper()
	replacement := fake.NewConn()
	replacement.SetStreaming(streaming)
	h.conns.Register(testToken, replacement)
	h.must(StreamHello{Claim: testToken, Generation: h.generation()})
	return replacement
}

func TestARefusalWhoseWriteFailedIsWrittenBeforeARestartReadsIt(t *testing.T) {
	t.Parallel()
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	t.Run("a task taken back from a foreign turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
		d := h.wantPrompts(1)[0].DeliveryID
		h.must(StreamTurnStart{Claim: testToken})
		replacement := reconnect(h, true)
		h.store.fail("PutDelivery", errBoom)
		_ = h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: d, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: replacement.Sequence()})
		h.store.fail("PutDelivery", nil)
		h.observe(runtime.Alive)

		h.restart()
		reconnect(h, false)
		if c := h.claim(); c.Pending == nil || c.ServingGeneration == 7 {
			t.Fatalf("after the restart: pending %+v serving %d, want the task still waiting, not served", c.Pending, c.ServingGeneration)
		}
	})
	t.Run("a mark cleared", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
		d := h.wantPrompts(1)[0].DeliveryID
		replacement := reconnect(h, false)
		h.store.fail("PutDelivery", errBoom)
		_ = h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: d, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: replacement.Sequence()})
		h.store.fail("PutDelivery", nil)
		h.observe(runtime.Alive)

		h.restart()
		if p := h.pending(); !p.DeliveredAt.IsZero() || p.MarkedBy != "" {
			t.Fatalf("after the restart: pending %+v, want the refused prompt's mark still cleared", p)
		}
	})
}

func TestAReplayedRefusalLeavesATaskANewerConnectionReSent(t *testing.T) {
	t.Parallel()
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	for _, tc := range []struct{ send, ack string }{
		{"C2's hello", "before the turn starts"}, {"C2's hello", "between the start and the refusal"}, {"C2's hello", "after the refusal"},
		{"a sweep", "before the turn starts"}, {"a sweep", "between the start and the refusal"}, {"a sweep", "after the refusal"},
	} {
		ack := tc.ack
		t.Run(tc.send+" re-sends, acknowledged "+ack, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.conn.FailPrompt(errBoom)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			d := h.pending().ID
			h.conn.FailPrompt(nil)
			charged := h.claim().Budgets

			backlog := fake.NewConn()
			h.conns.Register(testToken, backlog)
			newest := newGatedConn()
			h.conns.Register(testToken, newest)
			handle := func(ev Event) {
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("%T: %v", ev, err)
				}
			}
			if tc.send == "a sweep" {
				handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
			} else {
				handle(StreamHello{Claim: testToken, Generation: h.generation()})
			}
			if got := waitFor(t, "the re-send", newest.entered); got != d {
				t.Fatalf("re-sent %s, want %s", got, d)
			}
			if tc.send == "a sweep" {
				handle(StreamHello{Claim: testToken, Generation: h.generation()})
			}
			acknowledge := func() {
				newest.release <- struct{}{}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			}
			if ack == "before the turn starts" {
				acknowledge()
			}
			handle(StreamTurnStart{Claim: testToken})
			if ack == "between the start and the refusal" {
				acknowledge()
			}
			handle(StreamLateRefusal{Claim: testToken, DeliveryID: d, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: backlog.Sequence()})
			if ack == "after the refusal" {
				acknowledge()
			}

			newest.Conn.FailPrompt(busyRefusal())
			go func() {
				for range newest.entered {
					newest.release <- struct{}{}
				}
			}()
			h.must(StreamTurnEnd{Claim: testToken})
			h.must(StreamTurnStart{Claim: testToken})
			if run := h.claim().ServingRun(); run != 7 {
				t.Fatalf("while the task's own turn runs, the claim serves run %d, want 7", run)
			}
			h.must(StreamTurnEnd{Claim: testToken})
			if prompts := newest.Prompts(); len(prompts) != 1 {
				t.Fatalf("prompts through the newest connection = %+v, want only the re-send", prompts)
			}
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 || c.Budgets != charged {
				t.Fatalf("after the task's turn: pending %+v serving %d budgets %+v, want run 7 served and nothing charged",
					c.Pending, c.ServingGeneration, c.Budgets)
			}
		})
	}
}

func TestAFailedConfirmIsWrittenAgainWholeBeforeARestartReadsIt(t *testing.T) {
	t.Parallel()
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	for _, foreign := range []bool{false, true} {
		name := "the task's own turn"
		if foreign {
			name = "a foreign turn"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			d := h.wantPrompts(1)[0].DeliveryID
			h.store.fail("PutClaim", errBoom)
			_ = h.handle(StreamTurnStart{Claim: testToken})
			h.store.fail("PutClaim", nil)
			h.observe(runtime.Alive)

			h.restart()
			replacement := reconnect(h, true)
			if c := h.claim(); c.Pending == nil || c.ServingGeneration == 7 {
				t.Fatalf("after the restart: pending %+v serving %d, want the task held while its turn runs", c.Pending, c.ServingGeneration)
			}
			if !foreign {
				return
			}
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: d, Error: busy, Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: replacement.Sequence()})
			if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending after the replayed refusal = %+v, want it taken back unread", p)
			}
		})
	}
}

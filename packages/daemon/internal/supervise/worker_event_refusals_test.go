package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// sendRefusal is a late refusal of the recorded send p, arriving live on the connection numbered seq.
func sendRefusal(h *harness, p fake.Prompt, outcome runtime.Outcome, seq uint64) StreamLateRefusal {
	return StreamLateRefusal{Claim: h.token, DeliveryID: p.DeliveryID, SendID: p.SendID, Error: "agent busy",
		Outcome: outcome, ConnSequence: seq}
}

// A worker that acknowledges a prompt and then refuses it (Oh My Pi's refusal after the
// acknowledgement, the Claude Code bridge's busy answer) leaves a send whose result read sent: the
// lane records the refusal under that send, so it reads as not delivered, and the task sent again
// goes under a send of its own, which reads as delivered.
func TestAPromptRefusedAfterItsAcknowledgementIsRecordedUnderItsSend(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	refused := h.wantPrompts(1)[0]
	h.m.Wait()
	h.conn.SetStreaming(false)
	h.must(sendRefusal(h, refused, runtime.OutcomePromptRefused, h.conn.Sequence()))
	h.advance(testRPC)
	h.observe(runtime.Alive)
	resent := h.wantPrompts(2)[1]
	h.m.Wait()
	got := events()
	if want := []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:prompt_refused"}; !slices.Equal(factsOf(got, refused.SendID), want) {
		t.Fatalf("facts of the refused send = %v, want %v; all events %+v", factsOf(got, refused.SendID), want, got)
	}
	if want := []string{"prompt:retry of operator task", "prompt_result:sent"}; resent.SendID == refused.SendID || !slices.Equal(factsOf(got, resent.SendID), want) {
		t.Fatalf("facts of the send of the task again (%s) = %v, want %v", resent.SendID, factsOf(got, resent.SendID), want)
	}
	if r := sendReading(got, refused.SendID); r != readNotDelivered || !delivered(got, resent.SendID) {
		t.Fatalf("the refused send, its sent result before its refusal, reads %q, and the send again delivered %t; want %q and true",
			r, delivered(got, resent.SendID), readNotDelivered)
	}
}

// A refusal of a send still in flight is recorded under that send however it falls against the
// process's end, each read before the send returns: with the process running, before the process
// is let go, and after the process was let go and its send forgotten. Each time the lane holds one
// refusal of the send and it reads as not delivered.
func TestARefusalReadDuringItsSendIsRecordedUnderItsSend(t *testing.T) {
	type step int
	const (
		refuse step = iota
		letGo
	)
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"the refusal, then the send returns", []step{refuse}},
		{"the refusal, then the process is let go", []step{refuse, letGo}},
		{"the process is let go, then the refusal", []step{letGo, refuse}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			events := workerFacts(h)
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the blocked prompt", gated.entered)
			send := gated.lastSend()
			gated.SetStreaming(false)
			for _, s := range tc.steps {
				var ev Event = StreamLateRefusal{Claim: h.token, DeliveryID: send.Delivery, SendID: send.ID, Error: "agent busy",
					Outcome: runtime.OutcomeAgentBusy, ConnSequence: gated.Sequence()}
				if s == letGo {
					ev = RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
				}
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			gated.release <- struct{}{}
			h.m.Wait()
			got := events()
			facts := factsOf(got, send.ID)
			if !slices.Contains(facts, "prompt_refused:agent_busy") || !slices.Contains(facts, "prompt_result:sent") {
				t.Fatalf("facts of the refused send = %v, want its sent result and its refusal", facts)
			}
			if n := len(slices.DeleteFunc(slices.Clone(facts), func(f string) bool { return !strings.HasPrefix(f, "prompt_refused:") })); n != 1 {
				t.Fatalf("refusals of the send = %d (%v), want one", n, facts)
			}
			if r := sendReading(got, send.ID); r != readNotDelivered {
				t.Fatalf("the refused send reads %q, want %q whatever the order of its facts: %v", r, readNotDelivered, facts)
			}
		})
	}
}

// A late refusal of an earlier send of the task, still outstanding after the wait for its turn ran
// out and the task went again under its own id, is recorded under that earlier send: it reads as
// not delivered, and the later send, which nothing refused, as delivered. A task keeps its one
// delivery id across the take-back (Delivery), so only the send ids tell the two sends apart.
func TestALateRefusalOfAnEarlierOutstandingPromptIsRecordedUnderItsSend(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.advance(testRPC)
	h.observe(runtime.Alive)
	later := h.wantPrompts(2)[1]
	if later.DeliveryID != first.DeliveryID || later.SendID == first.SendID || !slices.Contains(h.outstanding(), first.DeliveryID) {
		t.Fatalf("after the resend: prompts %+v then %+v, outstanding %v; want a second send of the task under its id %s, the earlier prompt still outstanding",
			first, later, h.outstanding(), first.DeliveryID)
	}
	h.must(sendRefusal(h, first, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.Wait()
	got := events()
	if !slices.Contains(factsOf(got, first.SendID), "prompt_refused:agent_busy") || delivered(got, first.SendID) {
		t.Fatalf("facts of the earlier send = %v, want its refusal recorded", factsOf(got, first.SendID))
	}
	if !delivered(got, later.SendID) {
		t.Fatalf("facts of the later send = %v, want it read as delivered", factsOf(got, later.SendID))
	}
}

// One send's refusal can reach the daemon live and again replayed on a later connection: the lane
// records one refusal of the send.
func TestARefusalReadTwiceIsRecordedOnce(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	replayed := sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()+1)
	replayed.Replayed = true
	h.must(replayed)
	h.m.Wait()
	if facts, want := factsOf(events(), sent.SendID), []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:agent_busy"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the send = %v, want %v", facts, want)
	}
}

// A refusal whose answer carries no machine-readable code (OutcomeUnrecognised, which is "") still
// names a reason, as the lane's contract requires of every refusal.
func TestARefusalWithNoCodeNamesItUnrecognised(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeUnrecognised, h.conn.Sequence()))
	h.m.Wait()
	if facts := factsOf(events(), sent.SendID); !slices.Contains(facts, "prompt_refused:unrecognised") {
		t.Fatalf("facts of the send = %v, want its refusal named unrecognised", facts)
	}
}

// The steps of TestAReplayedRefusalOnlyClearsTheMarkItsPromptSet, read on the worker lane. A restart
// re-sends the delivery the earlier daemon's send was acknowledged under, and the shim replays Oh
// My Pi's refusal of that earlier send while the re-send is in flight. The refusal names the
// earlier send, so the re-send, which the worker acknowledged, reads as delivered.
func TestAReplayedRefusalOfAnEarlierSendLeavesTheReSendDelivered(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]

	h.restart()
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the re-send", gated.entered)
	resend := gated.lastSend()
	if resend.Delivery != first.DeliveryID {
		t.Fatalf("the restart re-sent %s, want %s: this test proves nothing", resend.Delivery, first.DeliveryID)
	}
	replayed := sendRefusal(h, first, runtime.OutcomeAgentBusy, gated.Sequence())
	replayed.Replayed = true
	if err := h.m.Handle(h.ctx, replayed); err != nil {
		t.Fatal(err)
	}
	gated.release <- struct{}{}
	h.m.Wait()
	got := events()
	if !delivered(got, resend.ID) {
		t.Fatalf("facts of the re-send = %v, want it read as delivered: the replayed refusal answered the earlier send", factsOf(got, resend.ID))
	}
	// The restart left this machine no record of the earlier send, so its refusal is that send's
	// result (recordPromptRefused).
	if facts := factsOf(got, first.SendID); !slices.Contains(facts, "prompt_result:refused") || sendReading(got, first.SendID) != readNotDelivered {
		t.Fatalf("facts of the earlier send = %v, read %q; want its refusal recorded and the send read %q",
			facts, sendReading(got, first.SendID), readNotDelivered)
	}
}

// The steps of TestAReplayedCopyOfAnAnsweredRefusalChargesNothing, read on the worker lane. A send
// lost in transit is sent again, and Oh My Pi refuses the delivery outright; the shim answers the
// re-send and replays the same answer for the lost send. Neither send was accepted, so the lane
// records no prompt_refused: the lost send's result is the transport's error, and the re-send's is
// refused.
func TestAReplayedCopyOfAnOutrightRefusalRecordsNoRefusal(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(errBoom)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.conn.RefusePrompt("the model provider refused the request")
	h.observe(runtime.Alive)
	if second := h.wantPrompts(2)[1]; second.DeliveryID != first.DeliveryID {
		t.Fatalf("the re-send went under %s, want the lost send's %s: this test proves nothing", second.DeliveryID, first.DeliveryID)
	}
	replayed := sendRefusal(h, first, runtime.OutcomeUnrecognised, h.conn.Sequence())
	replayed.Replayed = true
	h.must(replayed)
	h.m.Wait()
	for _, event := range events() {
		if event.Kind == workerevent.PromptRefused {
			t.Fatalf("the lane recorded %+v, want no prompt_refused: neither send was accepted", event)
		}
	}
}

// The steps of TestAReplayedRefusalLeavesTheReSendUnderItsIdUnanswered, read on the worker lane,
// with the replayed refusal of the earlier daemon's send read before and after the re-send's
// acknowledgement: in both orders the refusal names the earlier send, and the re-send reads as
// delivered.
func TestAReplayedRefusalLeavesTheReSendDeliveredInEitherOrder(t *testing.T) {
	for _, refusalFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("refusal before the acknowledgement %t", refusalFirst), func(t *testing.T) {
			h := newBareHarness(t)
			events := workerFacts(h)
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0]
			h.restart()
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			if err := h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the re-send", gated.entered)
			resend := gated.lastSend()
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
				t.Fatal(err)
			}
			replayed := sendRefusal(h, first, runtime.OutcomeAgentBusy, gated.Sequence())
			replayed.Replayed = true
			if refusalFirst {
				if err := h.m.Handle(h.ctx, replayed); err != nil {
					t.Fatal(err)
				}
			}
			gated.release <- struct{}{}
			h.m.Wait()
			if !refusalFirst {
				h.must(replayed)
			}
			h.m.Wait()
			got := events()
			if r := sendReading(got, first.SendID); !delivered(got, resend.ID) || r != readNotDelivered {
				t.Fatalf("the re-send delivered %t (%v); the earlier send, holding a sent result and a refusal, reads %q (%v); want true and %q",
					delivered(got, resend.ID), factsOf(got, resend.ID), r, factsOf(got, first.SendID), readNotDelivered)
			}
		})
	}
}

// A send whose wait ran out was never answered, so a refusal of it is its answer: one the shim
// replays on a later connection (StreamLateRefusal.Replayed) is recorded under the send, which
// reads not delivered. A refusal on the connection that sent the send reaches the same record, and
// is tested end to end, through the stream, in
// TestARefusalOnTheConnectionOfASendWhoseWaitRanOutIsRecorded.
func TestAReplayedRefusalOfASendWhoseWaitRanOutIsRecorded(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	refusal := sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()+1)
	refusal.Replayed = true
	h.must(refusal)
	h.m.Wait()
	got := events()
	if facts, want := factsOf(got, sent.SendID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_refused:agent_busy"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the send whose wait ran out = %v, want %v", facts, want)
	}
	if r := sendReading(got, sent.SendID); r != readNotDelivered {
		t.Fatalf("the send reads %q, want %q", r, readNotDelivered)
	}
}

// A refusal of a send this machine never made, an earlier daemon's whose prompt that daemon
// recorded on this lane, is that send's result, `refused`: this machine never saw the worker
// accept it, so it cannot say the worker took it first.
func TestARefusalOfASendThisDaemonNeverMadeIsItsResult(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	earlier := fake.Prompt{DeliveryID: sent.DeliveryID, SendID: sent.DeliveryID + runtime.SendSeparator + "ANEARLIERDAEMONSSEND"}
	replayed := sendRefusal(h, earlier, runtime.OutcomeUnrecognised, h.conn.Sequence())
	replayed.Replayed = true
	h.must(replayed)
	h.m.Wait()
	got := events()
	if want := []string{"prompt_result:refused"}; !slices.Equal(factsOf(got, earlier.SendID), want) {
		t.Fatalf("facts of the earlier daemon's send = %v, want %v", factsOf(got, earlier.SendID), want)
	}
	if r := sendReading(got, earlier.SendID); r != readNotDelivered || !delivered(got, sent.SendID) {
		t.Fatalf("the earlier daemon's send reads %q, this machine's delivered %t; want %q and true",
			r, delivered(got, sent.SendID), readNotDelivered)
	}
}

// A refusal whose write the store refuses is recorded by the next refusal of that send: the send
// is marked refused only once its write lands.
func TestARefusalWhoseWriteFailsIsRecordedByTheNextOne(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []workerevent.Event
	failing := true
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		if event.Kind == workerevent.PromptRefused && failing {
			failing = false
			return errors.New("the store is down")
		}
		events = append(events, event)
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	if facts := factsOf(events, sent.SendID); !slices.Contains(facts, "prompt_refused:agent_busy") {
		t.Fatalf("facts of the send = %v, want the refusal the second one recorded", facts)
	}
}

// recordedRefusal fails t unless the lane holds the agent's busy refusal of send (prompt_refused,
// agent_busy), whatever the decision that read it made of it.
func recordedRefusal(t *testing.T, events []workerevent.Event, send fake.Prompt) {
	t.Helper()
	if facts := factsOf(events, send.SendID); !slices.Contains(facts, "prompt_refused:agent_busy") {
		t.Fatalf("facts of the refused send = %v, want its refusal recorded although the decision ended before the fence", facts)
	}
}

// A late refusal is recorded under its send when the decision that reads it ends because the read
// a refused claim write owes has not landed (handle's awaitRead): the refusal is a fact of the
// worker whatever the machine makes of it.
func TestALateRefusalIsRecordedWhileAReadIsOwed(t *testing.T) {
	var events func() []workerevent.Event
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) { events = workerFacts(h) })
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	s.mu.Lock()
	s.readsFail = true
	s.mu.Unlock()
	s.refuseWhere(func(string, Claim) bool { return true })
	_ = h.handle(StreamTurnStart{Claim: h.token})
	h.m.mu.Lock()
	owed := h.m.rereadOwed
	h.m.mu.Unlock()
	if owed == "" {
		t.Fatal("no read is owed after the refused write: this test proves nothing")
	}
	_ = h.handle(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.mu.Lock()
	owed = h.m.rereadOwed
	h.m.mu.Unlock()
	if owed == "" {
		t.Fatal("the read landed before the refusal was read, so its decision went on to the fence: this test proves nothing")
	}
	recordedRefusal(t, events(), sent)
}

// A late refusal is recorded under its send when the decision that reads it ends at a repair the
// store refuses: the claim write an earlier decision left owed.
func TestALateRefusalIsRecordedWhenItsRepairIsRefused(t *testing.T) {
	var events func() []workerevent.Event
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) { events = workerFacts(h) })
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	refusal := s.err
	s.mu.Lock()
	s.err = errors.New("the database closed the connection")
	s.mu.Unlock()
	s.refuseWhere(func(string, Claim) bool { return true })
	_ = h.handle(StreamTurnStart{Claim: h.token})
	h.m.mu.Lock()
	owes := h.m.owedWrite != nil
	h.m.mu.Unlock()
	if !owes {
		t.Fatal("no claim write is owed after the failed write: this test proves nothing")
	}
	s.mu.Lock()
	s.err = refusal
	s.mu.Unlock()
	if err := h.handle(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence())); !errors.Is(err, refusal) {
		t.Fatalf("the refusal's decision returned %v, want the store's refusal of its repair: this test proves nothing", err)
	}
	recordedRefusal(t, events(), sent)
}

// A late refusal is recorded under its send when the decision that reads it ends at a settle that
// fails: a suspended claim's unconfirmed production check task is put to the look fence, whose read
// fails.
func TestALateRefusalIsRecordedWhenItsSettleFails(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, ID: "outbox:1", Row: 1, Task: "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: CheckLook{Look: 1, OpenedAt: h.clock.Now()}, LookID: "LOOKID00000000000000000001"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	if p := h.claim().Pending; p == nil || p.CheckLook.Look != 1 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the suspension = %+v, want the look task unconfirmed: this test proves nothing", p)
	}
	failed := errors.New("the look fence could not be read")
	h.m.mu.Lock()
	h.m.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) { return false, failed }
	h.m.mu.Unlock()
	if err := h.handle(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence())); !errors.Is(err, failed) {
		t.Fatalf("the refusal's decision returned %v, want the settle's failed read: this test proves nothing", err)
	}
	recordedRefusal(t, events(), sent)
}

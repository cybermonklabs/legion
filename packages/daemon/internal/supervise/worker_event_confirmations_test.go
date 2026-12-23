package supervise

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// The lane holds a row back only behind an earlier row it can read, and a write that has not
// committed is not one, so a send's result whose write stalled can land after a later send's
// events: the process the first send went to was let go while that write waited, its refusal moved
// the task to a delivery of its own, and that delivery went to the
// relaunched process. Paired by send, the lane still says which send was delivered: the later one,
// though the earlier one's sent result is the last fact the lane holds.
func TestAStalledResultCommittedAfterALaterPromptStillPairsBySend(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []workerevent.Event
	first, stall, stalled := "", make(chan struct{}), make(chan string, 1)
	laterResult := make(chan string, 1)
	releaseStall := sync.OnceFunc(func() { close(stall) })
	t.Cleanup(releaseStall)
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		if first == "" && event.Kind == workerevent.Prompt {
			first = event.Send
		}
		held := event.Kind == workerevent.PromptResult && event.Send == first &&
			!slices.ContainsFunc(events, func(e workerevent.Event) bool { return e.Kind == workerevent.PromptResult && e.Send == first })
		mu.Unlock()
		if held {
			stalled <- event.Send
			<-stall
		}
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		if event.Kind == workerevent.PromptResult && event.Send != first {
			select {
			case laterResult <- event.Send:
			default:
			}
		}
		return nil
	}
	recorded := func() []workerevent.Event {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
	handle := func(ev Event) {
		t.Helper()
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	handle(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	earlier := waitFor(t, "the stalled result", stalled)
	handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	handle(StreamLateRefusal{Claim: h.token, DeliveryID: runtime.SendDelivery(earlier), SendID: earlier, Error: "agent busy",
		Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
	relaunched := make(chan string, 1)
	h.store.mu.Lock()
	h.store.onPut = func(c Claim) {
		if c.State == StateLaunching && c.Locator != nil {
			select {
			case relaunched <- string(c.Token):
			default:
			}
		}
	}
	h.store.mu.Unlock()
	handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
	waitFor(t, "the relaunch to record its process", relaunched)
	if c := h.m.Claim(); c.State != StateLaunching || c.Locator == nil {
		t.Fatalf("after relaunch: claim state %s, locator %v", c.State, c.Locator)
	}
	h.conns.Register(h.token, h.conn)
	handle(StreamHello{Claim: h.token, Generation: h.generation()})
	handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	later := waitFor(t, "the later send's result", laterResult)
	releaseStall()
	h.m.Wait()
	got := recorded()
	at := func(send string) int {
		return slices.IndexFunc(got, func(e workerevent.Event) bool { return e.Kind == workerevent.PromptResult && e.Send == send })
	}
	if at(earlier) < at(later) {
		t.Fatalf("the earlier result landed at %d, before the later one at %d: the stall did not reorder the lane; events %+v", at(earlier), at(later), got)
	}
	if facts := factsOf(got, later); len(facts) != 2 || !strings.HasPrefix(facts[0], "prompt:") || facts[1] != "prompt_result:sent" || !delivered(got, later) {
		t.Fatalf("facts of the later send %s = %v, want its own prompt and its sent result, read as delivered", later, facts)
	}
	if facts := factsOf(got, earlier); !slices.Contains(facts, "prompt_refused:agent_busy") || facts[len(facts)-1] != "prompt_result:sent" ||
		sendReading(got, earlier) != readNotDelivered {
		t.Fatalf("facts of the earlier send %s = %v, want its refusal and its stalled sent result last, read as %q", earlier, facts, readNotDelivered)
	}
}

// Acceptance's case: a send whose wait ran out, whose frame the worker then ran. Its result reads
// timeout. The worker's result of the turn the daemon never matched to a prompt names that send and
// says its agent ran a turn (StreamPromptResult.AgentInvoked), so the lane records prompt_confirmed
// under that send, which reads as delivered; the same result confirms the task.
func TestASendWhoseWaitRanOutAndWasTakenReadsDelivered(t *testing.T) {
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
	if got := events(); !unknown(got, sent.SendID) || delivered(got, sent.SendID) {
		t.Fatalf("facts of the send after its wait ran out = %v, want it read as unknown", factsOf(got, sent.SendID))
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	h.m.Wait()
	got := events()
	if p := h.pending(); p.ConfirmedAt.IsZero() && !p.Ran {
		t.Fatalf("pending after the result = %+v, want the machine to have taken the delivery as run: this test proves nothing", p)
	}
	want := []string{"prompt:implementer start", "prompt_result:timeout", "prompt_confirmed:"}
	if facts := factsOf(got, sent.SendID); !slices.Equal(facts, want) {
		t.Fatalf("facts of the send = %v, want %v", facts, want)
	}
	if !delivered(got, sent.SendID) || unknown(got, sent.SendID) {
		t.Fatalf("the send the worker ran reads delivered %t unknown %t, want true and false", delivered(got, sent.SendID), unknown(got, sent.SendID))
	}
}

// A send whose wait ran out and which nothing confirms reads as unknown: the frame was written, so
// the worker may run it yet, and the lane says neither that it ran nor that it did not.
func TestASendWhoseWaitRanOutAndIsNeverConfirmedReadsUnknown(t *testing.T) {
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
	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	later := h.wantPrompts(2)[1]
	h.m.Wait()
	got := events()
	if want := []string{"prompt:implementer start", "prompt_result:timeout"}; !slices.Equal(factsOf(got, sent.SendID), want) {
		t.Fatalf("facts of the send whose wait ran out = %v, want %v", factsOf(got, sent.SendID), want)
	}
	if !unknown(got, sent.SendID) || delivered(got, sent.SendID) {
		t.Fatalf("the send reads unknown %t delivered %t, want true and false", unknown(got, sent.SendID), delivered(got, sent.SendID))
	}
	if later.SendID == sent.SendID || !delivered(got, later.SendID) {
		t.Fatalf("facts of the send after it (%s) = %v, want its own sent result", later.SendID, factsOf(got, later.SendID))
	}
}

// Two sends of one delivery both time out, and the shim (the real shimwire.Dedupe) forwarded only
// the first: it holds every later send of a delivery while the first is unanswered. The worker runs
// the first, and its result names that send's request id, so the lane confirms exactly that send:
// the first reads delivered, and the second stays unknown because its own wait also timed out.
func TestAConfirmationNamesTheSendTheShimForwardedNotTheNewest(t *testing.T) {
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
	first := h.wantPrompts(1)[0]
	h.m.Wait()
	h.observe(runtime.Alive)
	second := h.wantPrompts(2)[1]
	h.m.Wait()
	if second.DeliveryID != first.DeliveryID || second.SendID == first.SendID {
		t.Fatalf("UNKNOWN: the second send %+v is not a new send of %s, so the shim has no send to hold", second, first.DeliveryID)
	}
	var shim shimwire.Dedupe
	var forwarded []string
	for _, p := range h.prompts() {
		if forward, replies := shim.DaemonFrame(shimwire.Prompt{ID: p.SendID, DeliveryID: p.DeliveryID, Message: p.Message}); forward {
			forwarded = append(forwarded, p.SendID)
		} else if len(replies) != 0 {
			t.Fatalf("UNKNOWN: the shim answered the held send %s itself with %+v", p.SendID, replies)
		}
	}
	if !slices.Equal(forwarded, []string{first.SendID}) {
		t.Fatalf("UNKNOWN: the shim forwarded %v, want the first send %s alone", forwarded, first.SendID)
	}
	fanout := shim.AgentFrame(shimwire.Response{ID: first.SendID, Command: shimwire.TypePrompt, Success: true})
	if len(fanout) != 1 || fanout[0].(shimwire.Response).ID != second.SendID {
		t.Fatalf("UNKNOWN: the worker's acknowledgement fanned out to %+v, want the held send %s", fanout, second.SendID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID, AgentInvoked: true,
		Status: shimwire.PromptStatusCompleted})
	h.m.Wait()
	if p := h.pending(); p.ConfirmedAt.IsZero() && !p.Ran {
		t.Fatalf("UNKNOWN: pending after the result = %+v, the machine did not take the delivery as run", p)
	}
	got := events()
	if facts, want := factsOf(got, first.SendID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_confirmed:"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the send the worker ran = %v, want %v", facts, want)
	}
	if r := sendReading(got, second.SendID); r != readUnknown || slices.Contains(factsOf(got, second.SendID), "prompt_confirmed:") {
		t.Fatalf("the send the shim held reads %q with facts %v, want %q and no confirmation", r, factsOf(got, second.SendID), readUnknown)
	}
	if r := sendReading(got, first.SendID); r != readDelivered {
		t.Fatalf("the send the worker ran reads %q, want %q", r, readDelivered)
	}
}

// A send whose wait ran out under an earlier daemon is confirmed by the daemon after the restart
// that reads the worker's result of it: this machine holds no record of the send, and the result's
// request id names it, so the earlier send reads delivered.
func TestAConfirmationAfterARestartNamesTheEarlierDaemonsSend(t *testing.T) {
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
	first := h.wantPrompts(1)[0]
	h.m.Wait()
	h.restart()
	h.m.deps.WorkerEvent = h.deps.WorkerEvent
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted}); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	if p := h.pending(); p.ConfirmedAt.IsZero() && !p.Ran {
		t.Fatalf("UNKNOWN: pending after the result = %+v, the restarted machine did not take the delivery as run", p)
	}
	got := events()
	if facts, want := factsOf(got, first.SendID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_confirmed:"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the earlier daemon's send = %v, want %v", facts, want)
	}
	if r := sendReading(got, first.SendID); r != readDelivered {
		t.Fatalf("the earlier daemon's send the worker ran reads %q, want %q", r, readDelivered)
	}
}

// A result that ran no turn (the agent was busy) says the worker did not take the send, so it
// confirms nothing: the send whose wait ran out stays unknown.
func TestAResultThatRanNoTurnConfirmsNothing(t *testing.T) {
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
	_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		Error: busyWords, Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy})
	h.m.Wait()
	got := events()
	if facts := factsOf(got, sent.SendID); slices.Contains(facts, "prompt_confirmed:") || !unknown(got, sent.SendID) {
		t.Fatalf("facts of the send = %v, read %q; want no confirmation and %q", facts, sendReading(got, sent.SendID), readUnknown)
	}
}

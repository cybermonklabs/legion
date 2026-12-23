package supervise

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The shim forwards the first frame and holds a second send of the same delivery until its answer.
func TestClosedSendCanBeConfirmedOrRefused(t *testing.T) {
	for _, scenario := range []string{"held send times out", "held send accepted", "replayed refusal"} {
		t.Run(scenario, func(t *testing.T) {
			h := newBareHarness(t)
			events := workerFacts(h)
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			h.conn.FailPrompt(fmt.Errorf("%w: connection closed", runtime.ErrPromptWritten))
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0]
			h.m.Wait()
			if facts := factsOf(events(), first.SendID); !slices.Contains(facts, "prompt_result:closed") {
				t.Fatalf("closed send has facts %v, want prompt_result:closed", facts)
			}
			if got := sendReading(events(), first.SendID); got != readUnknown {
				t.Fatalf("closed send reads %q, want unknown: %v", got, factsOf(events(), first.SendID))
			}
			var shim shimwire.Dedupe
			forward, _ := shim.DaemonFrame(shimwire.Prompt{ID: first.SendID, DeliveryID: first.DeliveryID})
			if !forward {
				t.Fatal("shim did not forward first send")
			}
			if scenario == "replayed refusal" {
				shim.AgentFrame(shimwire.Response{ID: first.SendID, Command: shimwire.TypePrompt, Success: false})
				r := sendRefusal(h, first, runtime.OutcomeAgentBusy, h.conn.Sequence()+1)
				r.Replayed = true
				h.must(r)
				if got := sendReading(events(), first.SendID); got != readNotDelivered {
					t.Fatalf("refused closed send reads %q, want not delivered: %v", got, factsOf(events(), first.SendID))
				}
				return
			}
			if scenario == "held send times out" {
				h.conn.FailPrompt(fmt.Errorf("%w: deadline", runtime.ErrPromptUnanswered))
			} else {
				h.conn.FailPrompt(nil)
			}
			h.observe(runtime.Alive)
			second := h.wantPrompts(2)[1]
			h.m.Wait()
			if first.DeliveryID != second.DeliveryID || first.SendID == second.SendID {
				t.Fatalf("invalid sends: %+v %+v", first, second)
			}
			forward, replies := shim.DaemonFrame(shimwire.Prompt{ID: second.SendID, DeliveryID: second.DeliveryID})
			if forward || len(replies) != 0 {
				t.Fatalf("shim did not hold second send: %v %v", forward, replies)
			}
			if fanout := shim.AgentFrame(shimwire.Response{ID: first.SendID, Command: shimwire.TypePrompt, Success: true}); len(fanout) != 1 {
				t.Fatalf("ack fanout = %v", fanout)
			}
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
			h.m.Wait()
			got := events()
			if r := sendReading(got, first.SendID); r != readDelivered {
				t.Fatalf("worker's closed send reads %q, want delivered: %v", r, factsOf(got, first.SendID))
			}
			want := readUnknown
			if scenario == "held send accepted" {
				want = readDelivered
			}
			if r := sendReading(got, second.SendID); r != want {
				t.Fatalf("held send reads %q, want %q: %v", r, want, factsOf(got, second.SendID))
			}
		})
	}
}

func TestClosedSentinelIsNotTheDeadline(t *testing.T) {
	if errors.Is(runtime.ErrPromptWritten, runtime.ErrPromptUnanswered) {
		t.Fatal("connection close must not be a deadline")
	}
}

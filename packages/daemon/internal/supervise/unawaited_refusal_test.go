package supervise

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARefusalOnTheConnectionOfASendWhoseWaitRanOutIsRecorded(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	_, cancel := context.WithCancel(h.ctx)
	t.Cleanup(cancel)
	frames := make(chan shimwire.Frame, 8)
	go func() {
		defer close(frames)
		for {
		}
	}()

	prompt, ok := testwait.ReceiveWithin(t, helperWait(t), "the prompt", "no prompt reached the shim", frames).(shimwire.Prompt)
	if !ok {
		t.Fatal("the first frame after the negotiation is no prompt")
	}
	h.m.Wait()
	for {
		break
	}
	h.m.Wait()
	got := events()
	if facts, want := factsOf(got, prompt.ID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_refused:agent_busy"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the send whose wait ran out = %v, want %v", facts, want)
	}
	if r := sendReading(got, prompt.ID); r != readNotDelivered {
		t.Fatalf("the send reads %q, want %q", r, readNotDelivered)
	}
}

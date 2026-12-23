package supervise

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A send whose wait ran out was written, and Oh My Pi can still refuse it on the connection that
// carried it after the daemon stopped waiting. Through the real stream and Machine: the prompt goes
// out on the stream, its wait runs out (prompt_result timeout), and the refusal that comes on that
// connection afterwards is an unawaited LateRefusal of that connection, which reaches the Machine
// as the daemon's supervisor maps it (superviseEventOf) and is recorded under the send as
// prompt_refused, which reads not delivered.
func TestARefusalOnTheConnectionOfASendWhoseWaitRanOutIsRecorded(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	ctx, cancel := context.WithCancel(h.ctx)
	t.Cleanup(cancel)
	listener, conn, shim := registerShim(t, ctx, h, time.Second, "unawaited-refusal-boot")
	writer, reader := shimwire.NewWriter(shim), shimwire.NewReader(shim)
	// The shim answers the negotiation a send makes ahead of its prompt, as the shim does, and
	// hands every other frame to the test, answering none of them.
	var writing sync.Mutex
	write := func(frame shimwire.Frame) error {
		writing.Lock()
		defer writing.Unlock()
		return writer.WriteFrame(frame)
	}
	frames := make(chan shimwire.Frame, 8)
	go func() {
		defer close(frames)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			if negotiation, ok := frame.(shimwire.NegotiateProtocol); ok {
				_ = write(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
				continue
			}
			frames <- frame
		}
	}()

	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	prompt, ok := testwait.ReceiveWithin(t, helperWait(t), "the prompt", "no prompt reached the shim", frames).(shimwire.Prompt)
	if !ok {
		t.Fatal("the first frame after the negotiation is no prompt")
	}
	// The shim answers nothing, so the send's wait runs out.
	h.m.Wait()
	if err := write(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: false,
		Error: "Agent is busy", Code: shimwire.CodeSessionBusy}); err != nil {
		t.Fatal(err)
	}
	for {
		event := testwait.ReceiveWithin(t, helperWait(t), "the refusal", "the refusal of the send whose wait ran out did not reach the stream's events", listener.Events())
		refusal, ok := event.(stream.LateRefusal)
		if !ok {
			continue
		}
		if !refusal.Unanswered || refusal.Replayed || refusal.ConnSequence != conn.Sequence() || refusal.SendID != prompt.ID {
			t.Fatalf("the refusal = %#v, want an unawaited one of send %s on connection %d", refusal, prompt.ID, conn.Sequence())
		}
		mapped, _ := superviseEventOf(refusal)
		h.must(mapped)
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

package agentstream_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

// A session given a replay, a history page, an interrupt answer and a watch answers after Reset as
// one no test seeded: no responder for its replay, its page or its interrupt, nothing counted, and,
// once it responds again, an empty replay rather than the one seeded before. The reads before the
// reset are the control that each seed was in place. A viewer attached before the reset still
// receives what is published after it, beside a viewer that subscribed after it.
func TestAResetRelayAnswersAsANeverSeededSessionAndKeepsItsViewers(t *testing.T) {
	const sessionID = "ses_reset"
	ctx := t.Context()
	memory := agentstream.NewMemory()
	var before, after []string
	unsubscribe, err := memory.Subscribe(sessionID, func(frame agentstream.Frame) { before = append(before, string(frame)) })
	if err != nil {
		t.Fatalf("subscribe the viewer attached before the reset: %v", err)
	}
	t.Cleanup(unsubscribe)

	const replay = `{"v":1,"session_id":"ses_reset","frames":[{"kind":"message","seq":1}]}`
	const page = `{"v":1,"kind":"history","session_id":"ses_reset","frames":[]}`
	const stopped = `{"v":1,"outcome":"nothing_to_stop"}`
	memory.SetReplay(sessionID, agentstream.Frame(replay))
	memory.SetHistory(sessionID, "cursor", agentstream.Frame(page))
	memory.SetInterrupt(sessionID, agentstream.Frame(stopped))
	if answer, err := memory.Interrupt(ctx, ctx, sessionID, "turn-1"); err != nil || string(answer) != stopped {
		t.Fatalf("Interrupt before the reset answered %q, %v; want the seeded %s", answer, err, stopped)
	}
	if err := memory.Watch(sessionID); err != nil {
		t.Fatalf("watch the session: %v", err)
	}
	if got, err := memory.Replay(ctx, sessionID); err != nil || string(got) != replay {
		t.Fatalf("Replay before the reset answered %q, %v; want the seeded %s", got, err, replay)
	}
	if got, err := memory.History(ctx, sessionID, "cursor"); err != nil || string(got) != page {
		t.Fatalf("History before the reset answered %q, %v; want the seeded %s", got, err, page)
	}
	if watches, interrupts := memory.Watches(sessionID), memory.Interrupts(sessionID); watches != 1 || !slices.Equal(interrupts, []string{"turn-1"}) {
		t.Fatalf("before the reset the session counted %d watches and the interrupts %v, want 1 and [turn-1]", watches, interrupts)
	}

	memory.Reset()

	if got, err := memory.Replay(ctx, sessionID); got != nil || !errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("Replay after the reset answered %q, %v; want ErrNoResponder, as for a session never seeded", got, err)
	}
	if got, err := memory.History(ctx, sessionID, "cursor"); got != nil || !errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("History after the reset answered %q, %v; want ErrNoResponder, as for a session never seeded", got, err)
	}
	if watches, interrupts := memory.Watches(sessionID), memory.Interrupts(sessionID); watches != 0 || len(interrupts) != 0 {
		t.Fatalf("after the reset the session counted %d watches and the interrupts %v, want none", watches, interrupts)
	}
	if answer, err := memory.Interrupt(ctx, ctx, sessionID, "turn-2"); answer != nil || !errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("Interrupt after the reset answered %q, %v; want ErrNoResponder, as for a session never seeded", answer, err)
	}
	memory.SetResponder(sessionID, true)
	if got, err := memory.Replay(ctx, sessionID); got != nil || err != nil {
		t.Fatalf("a responder's Replay after the reset answered %q, %v; want the empty replay of a session never seeded", got, err)
	}

	unsubscribeAfter, err := memory.Subscribe(sessionID, func(frame agentstream.Frame) { after = append(after, string(frame)) })
	if err != nil {
		t.Fatalf("subscribe a viewer after the reset: %v", err)
	}
	t.Cleanup(unsubscribeAfter)
	if viewers := memory.Viewers(sessionID); viewers != 2 {
		t.Fatalf("the session has %d viewers, want the one attached before the reset and the one after it", viewers)
	}
	const frame = `{"v":1,"kind":"message","seq":2}`
	memory.Publish(sessionID, agentstream.Frame(frame))
	if !slices.Equal(before, []string{frame}) || !slices.Equal(after, []string{frame}) {
		t.Fatalf("the viewer attached before the reset received %q and the one after it %q, want each %s once", before, after, frame)
	}
}

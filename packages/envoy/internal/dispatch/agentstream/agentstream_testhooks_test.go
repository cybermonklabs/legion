//go:build testhooks

package agentstream_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

func TestResetAnswersLeavesNoSessionAnswering(t *testing.T) {
	m := agentstream.NewMemory()
	ctx := context.Background()
	frame := agentstream.Frame(`{"type":"fixture"}`)
	m.SetReplay("s1", frame)
	m.SetResponder("s2", true)
	m.SetHistory("s1", "c1", frame)
	m.SetInterrupt("s1", frame)

	if replay, err := m.Replay(ctx, "s1"); err != nil || !slices.Equal(replay, frame) {
		t.Fatalf("Replay(s1) before reset = %q, %v; want %q and no error", replay, err, frame)
	}
	if replay, err := m.Replay(ctx, "s2"); err != nil || len(replay) != 0 {
		t.Fatalf("Replay(s2) before reset = %q, %v; want an empty answer and no error", replay, err)
	}
	if history, err := m.History(ctx, "s1", "c1"); err != nil || !slices.Equal(history, frame) {
		t.Fatalf("History before reset = %q, %v; want %q and no error", history, err, frame)
	}
	if interrupt, err := m.Interrupt(ctx, ctx, "s1", "turn-1"); err != nil || !slices.Equal(interrupt, frame) {
		t.Fatalf("Interrupt before reset = %q, %v; want %q and no error", interrupt, err, frame)
	}

	m.ResetAnswers()

	for _, sessionID := range []string{"s1", "s2"} {
		if replay, err := m.Replay(ctx, sessionID); !errors.Is(err, agentstream.ErrNoResponder) {
			t.Errorf("Replay(%q) after reset = %q, %v; want ErrNoResponder", sessionID, replay, err)
		}
	}
	if history, err := m.History(ctx, "s1", "c1"); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("History after reset = %q, %v; want ErrNoResponder", history, err)
	}
	if interrupt, err := m.Interrupt(ctx, ctx, "s1", "turn-1"); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("Interrupt after reset = %q, %v; want ErrNoResponder", interrupt, err)
	}

	// A responder the next row seeds without a replay answers with no frame, not the one the
	// reset cleared.
	m.SetResponder("s1", true)
	if replay, err := m.Replay(ctx, "s1"); err != nil || len(replay) != 0 {
		t.Errorf("Replay(s1) after reset and a new responder = %q, %v; want an empty answer and no error", replay, err)
	}
}

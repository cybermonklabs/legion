package driver

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestCheckpointFactsPreserveTurnDeadline(t *testing.T) {
	start := mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, TimeLimitSeconds: 3})
	start.At = time.Now().UTC()
	var f facts
	f = f.add(replayEvent{Event: start}, nil)
	cancel := mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1, Code: event.CodeCostLimit, Limit: "turn_seconds"})
	f = f.add(replayEvent{Event: cancel}, nil)
	var cp event.Checkpoint
	f.stamp(&cp)
	saved := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, cp)
	recovered := factsOf(decode[event.Checkpoint](t, saved), core.State{Turn: 1, Phase: core.Running})
	if want := start.At.Add(3 * time.Second); !recovered.open || !recovered.turn.Deadline.Equal(want) || recovered.turn.Limit != "turn_seconds" {
		t.Fatalf("checkpoint recovered deadline %s and limit %q; want %s and turn_seconds", recovered.turn.Deadline, recovered.turn.Limit, want)
	}
}

func TestCheckpointFactsPreserveModelAndSpend(t *testing.T) {
	t.Parallel()
	var f facts
	add := func(kind event.Kind, body any) {
		t.Helper()
		ev, err := event.New(kind, event.AuthorDriver, body)
		if err != nil {
			t.Fatal(err)
		}
		f = f.add(replayEvent{Event: ev}, nil)
	}
	add(event.KindTurnStarted, event.TurnStarted{Turn: 1})
	add(event.KindModelReply, event.ModelReply{Turn: 1, Provider: "openai", API: "openai-responses", Model: "m1", ServedModel: "m1-dated"})
	add(event.KindModelReply, event.ModelReply{Turn: 1, Provider: "other", API: "anthropic-messages", Model: "m2", Fault: &event.Fault{Status: 500}})
	add(event.KindCheckpoint, event.Checkpoint{Usage: &event.Usage{Input: 12}, Attempts: []event.Attempt{
		{Method: event.MethodRemote, Outcome: "failed", Usage: &event.Usage{Input: 2}},
		{Method: event.MethodSoft, Outcome: "chosen", Usage: &event.Usage{Input: 10}},
	}})
	// A checkpoint written before the outcome field accounted for failed attempts separately.
	add(event.KindCheckpoint, event.Checkpoint{Usage: &event.Usage{Input: 4}, Attempts: []event.Attempt{
		{Method: event.MethodSoft, Usage: &event.Usage{Input: 1}},
	}})
	cp := event.Checkpoint{Turn: &f.turn, Totals: f.totals}
	r := factsOf(cp, core.State{Turn: 1, Phase: core.Running})
	if r.turn.Provider != "openai" || r.turn.API != "openai-responses" || r.turn.ModelID != "m1" {
		t.Fatalf("resumed with route %s %s %s; want openai openai-responses m1", r.turn.Provider, r.turn.API, r.turn.ModelID)
	}
	if r.totals.Tokens != 17 || r.turn.Usage.Input != 17 {
		t.Fatalf("resumed with %d total tokens and %d turn input tokens; want 17 of each", r.totals.Tokens, r.turn.Usage.Input)
	}
}

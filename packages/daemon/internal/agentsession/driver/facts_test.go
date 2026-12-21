package driver

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestCheckpointFactsPreserveModelAndSpend(t *testing.T) {
	t.Parallel()
	var f facts
	add := func(kind event.Kind, body any) {
		t.Helper()
		ev, err := event.New(kind, event.AuthorDriver, body)
		if err != nil {
			t.Fatal(err)
		}
		f = f.add(ev, nil)
	}
	add(event.KindTurnStarted, event.TurnStarted{Turn: 1})
	add(event.KindModelReply, event.ModelReply{Turn: 1, Provider: "openai", API: "openai-responses", Model: "m1", ServedModel: "m1-dated"})
	add(event.KindModelReply, event.ModelReply{Turn: 1, Provider: "other", API: "anthropic-messages", Model: "m2", Fault: &event.Fault{Status: 500}})
	add(event.KindCheckpoint, event.Checkpoint{Usage: &event.Usage{Input: 12}, Attempts: []event.Attempt{
		{Method: event.MethodRemote, Outcome: "failed", Usage: &event.Usage{Input: 2}},
		{Method: event.MethodSoft, Outcome: "chosen", Usage: &event.Usage{Input: 10}},
	}})
	// The earlier format recorded only the chosen method's usage on the checkpoint itself.
	add(event.KindCheckpoint, event.Checkpoint{Usage: &event.Usage{Input: 4}, Attempts: []event.Attempt{
		{Method: event.MethodSoft, Reason: "no summary", Usage: &event.Usage{Input: 1}},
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

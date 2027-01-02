package driver

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestModelChargeRestoresTurnUsageOnReplay(t *testing.T) {
	t.Parallel()
	f := facts{}
	start := mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})
	f = f.add(replayEvent{Event: start}, nil)
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, AttemptID: "first", Usage: event.Usage{Input: 10, CostUSD: 0.25, Metered: true}})
	f = f.add(replayEvent{Event: reply}, nil)
	charge := mustEvent(t, event.KindModelCharge, event.AuthorDriver, event.ModelCharge{Turn: 1, Step: 2, AttemptID: "second", Usage: event.Usage{Input: 20, CostUSD: 0.5, Metered: true, Estimated: true}})
	f = f.add(replayEvent{Event: charge}, nil)
	if f.turn.Usage.Input != 30 || f.turn.Usage.CostUSD != 0.75 || !f.turn.Usage.Estimated || f.totals.Tokens != 30 || f.totals.CostUSD != 0.75 {
		t.Fatalf("replayed turn usage %+v and totals %+v; want both committed attempts once", f.turn.Usage, f.totals)
	}
	checkpoint := event.Checkpoint{Turn: &f.turn, Totals: f.totals}
	restored := factsOf(checkpoint, core.State{Turn: 1, Phase: core.Running})
	later := mustEvent(t, event.KindModelCharge, event.AuthorDriver, event.ModelCharge{Turn: 1, Step: 3, AttemptID: "third", Usage: event.Usage{Input: 2, CostUSD: 0.125, Metered: true}})
	restored = restored.add(replayEvent{Event: later}, nil)
	if restored.turn.Usage.Input != 32 || restored.turn.Usage.CostUSD != 0.875 ||
		!restored.turn.Usage.Estimated || restored.totals.Tokens != 32 || restored.totals.CostUSD != 0.875 {
		t.Fatalf("after checkpoint and later charge: turn %+v totals %+v", restored.turn.Usage, restored.totals)
	}
}

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	projectionChunkCap = 64 << 10
	mayHaveRunShown    = "This call may have run; its outcome is unknown."
)

func TestStockClientProjection(t *testing.T) {
	r := newRig(t, together)
	r.startAll()
	rich, plain := stockCaps{compaction: true, notices: true, subagents: true}, stockCaps{}

	live := r.dialStock(t, rich)
	parent := r.stockSession(t, live)
	live.prompt(parent, "e2e-projection-parent: start a subagent.", "").wait(t, 2*time.Minute)
	child := r.child(parent)
	r.waitEvent(child, "the child to end", event.KindSessionEnded, nil)
	childEnd := r.waitEvent(parent, "the child's end in the parent's log", event.KindInput, func(ev event.Event) bool {
		return decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(child)
	})
	r.waitEvent(parent, "the turn that took the child's end to end", event.KindTurnEnded, func(ev event.Event) bool {
		return slices.Contains(decode[event.TurnEnded](t, ev).InputSeqs, childEnd.Seq)
	})
	envoyFrom := uuid.New()
	envoySeq := r.legionInput(t, parent, event.SessionActor(envoyFrom), event.SourceEnvoy, "projection-envoy", "Envoy says hello.")
	dispatchSeq := r.legionInput(t, parent, event.Service("dispatch"), event.SourceDispatch, "projection-dispatch", "Dispatch says hello.")
	const summary = "The parent started one subagent."
	checkpoint := decode[event.Checkpoint](t, ofKind(r.events(parent), event.KindCheckpoint)[0])
	checkpoint.Method = event.MethodSoft
	summaryItem := event.Text(event.RoleUser, event.HarnessNotice("summary of the earlier conversation")+"\n\n"+summary)
	summaryItem.ID = "legion-summary"
	checkpoint.WindowItems = []event.Item{summaryItem, event.Text(event.RoleUser, "A window item after the summary.")}
	taken := []int64{envoySeq, dispatchSeq}
	turns := ofKind(r.events(parent), event.KindTurnStarted)
	next := decode[event.TurnStarted](t, turns[len(turns)-1]).Turn + 1
	cpSeq := r.writeFixture(t, parent,
		auditEvent(t, event.KindCheckpoint, checkpoint),
		auditEvent(t, event.KindTurnStarted, event.TurnStarted{Turn: next, InputSeqs: taken}),
		auditEvent(t, event.KindTurnEnded, event.TurnEnded{Turn: next, Code: event.CodeProviderError, InputSeqs: taken}),
	)[0]

	t.Run("rich_profile", func(t *testing.T) {
		testwait.Eventually(t, "the live client to see the child's end as a session message", func() bool {
			got := sessionMessages(live.client, parent, child)
			return len(got) == 1 && strings.Contains(got[0], "e2e-projection-child-end")
		})
		announcedFirst(t, live.client, parent, child)
		loader := r.stockLoad(t, rich, parent)
		ns := notificationsOf(loader.client, parent)
		entities := compactionUpdates(ns)
		if len(entities) != 1 || entities[0].CompactionId != acp.CompactionId(fmt.Sprintf("ckpt-%d", cpSeq)) || entities[0].Status != acp.CompactionStatusCompleted {
			t.Fatalf("session/load sent the compaction entities %+v, want one completed ckpt-%d", entities, cpSeq)
		}
		if blocks, ok := entities[0].Summary.Value(); !ok || len(blocks) != 1 || blocks[0].Text == nil || blocks[0].Text.Text != summary {
			t.Fatalf("the compaction entity's summary is %+v, want %q", blocks, summary)
		}
		entity := slices.IndexFunc(ns, func(n acp.SessionNotification) bool { return n.Update.CompactionUpdate != nil })
		window := slices.IndexFunc(ns, func(n acp.SessionNotification) bool {
			var marked bool
			return n.Meta.Get(legionacp.KeyCheckpoint, &marked) == nil && marked
		})
		if window < 0 || entity > window {
			t.Fatalf("the compaction entity is update %d and the first window item %d; want the entity first", entity, window)
		}
		announcedFirst(t, loader.client, parent, child)
		if got := sessionMessages(loader.client, parent, child); len(got) != 1 || !strings.Contains(got[0], "e2e-projection-child-end") {
			t.Fatalf("the child's end replayed as the session messages %q, want one with the child's final message", got)
		}
		if got := sessionMessages(loader.client, parent, envoyFrom); len(got) != 1 || got[0] != "Envoy says hello." {
			t.Fatalf("the envoy input replayed as the session messages %q, want one", got)
		}
		if _, text := userMessage(loader.client, parent, fmt.Sprintf("input-%d", dispatchSeq)); text != "[Dispatch message from service:dispatch]\nDispatch says hello." {
			t.Fatalf("the dispatch input replayed as %q", text)
		}
	})

	t.Run("plain_profile", func(t *testing.T) {
		loader := r.stockLoad(t, plain, parent)
		for _, n := range notificationsOf(loader.client, uuid.Nil) {
			if n.Update.CompactionUpdate != nil || n.Update.SubagentUpdate != nil || n.Update.Notice != nil || n.Update.SessionMessage != nil {
				t.Fatalf("a client with no capabilities got %+v", n.Update)
			}
		}
		for _, want := range []struct {
			seq         int64
			label, body string
			sender      string
		}{
			{envoySeq, "[Envoy message from session:" + envoyFrom.String() + "]\n", "Envoy says hello.", "session:" + envoyFrom.String()},
			{dispatchSeq, "[Dispatch message from service:dispatch]\n", "Dispatch says hello.", "service:dispatch"},
			{childEnd.Seq, "[Result of subagent " + child.String() + "]\n", "e2e-projection-child-end", "session:" + child.String()},
		} {
			chunks, text := userMessage(loader.client, parent, fmt.Sprintf("input-%d", want.seq))
			if len(chunks) < 2 || chunks[0].Update.UserMessageChunk.Content.Text.Text != want.label || !strings.Contains(text, want.body) {
				t.Fatalf("input %d replayed as %q in %d chunks, want the first line %q", want.seq, text, len(chunks), want.label)
			}
			var sender string
			if err := chunks[0].Meta.Get(legionacp.KeySender, &sender); err != nil || sender != want.sender {
				t.Fatalf("input %d names the sender %q (%v), want %q", want.seq, sender, err, want.sender)
			}
		}
		if text := loader.agentText(parent); !strings.Contains(text, "[Turn ended: provider_error]") {
			t.Fatalf("the agent text %q does not show the provider_error turn", text)
		}
	})

	t.Run("open_checkpoint", func(t *testing.T) {
		c := r.dialStock(t, plain)
		sid := r.stockSession(t, c)
		c.prompt(sid, "e2e-projection-open: one turn.", "").wait(t, time.Minute)
		if got := compactionUpdates(notificationsOf(r.stockLoad(t, rich, sid).client, sid)); len(got) != 0 {
			t.Fatalf("a session with only its open checkpoint replayed the compaction entities %+v", got)
		}
	})

	t.Run("legion_events", func(t *testing.T) { projectionLegionEvents(t, r) })
	t.Run("big_output", func(t *testing.T) { projectionBigOutput(t, r) })
	t.Run("commands", func(t *testing.T) { projectionCommands(t, r) })
}

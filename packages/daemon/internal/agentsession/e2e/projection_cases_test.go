package e2e

import (
	"encoding/json"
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

func projectionLegionEvents(t *testing.T, r *rig) {
	c := r.dialStock(t, stockCaps{})
	sid := r.stockSession(t, c)
	c.prompt(sid, "e2e-projection-events: one turn.", "").wait(t, time.Minute)
	const call, recorded = "projection-lost", "The driver lost this call. Check its effects before you run it again."
	r.writeFixture(t, sid,
		auditEvent(t, event.KindTurnStarted, event.TurnStarted{Turn: 2}),
		auditEvent(t, event.KindToolPlanned, event.ToolPlanned{Turn: 2, CallID: call, Name: "bash", Args: json.RawMessage(`{"command":"true"}`), Placement: event.PlacementDriver}),
		auditEvent(t, event.KindToolResult, event.ToolResult{CallID: call, Status: event.StatusMayHaveRun, Result: event.TextResult(recorded, true)}),
		auditEvent(t, event.KindTurnEnded, event.TurnEnded{Turn: 2, Code: event.CodeCostLimit}),
	)
	var shown, notices []string
	for _, n := range notificationsOf(r.stockLoad(t, stockCaps{notices: true}, sid).client, sid) {
		if u := n.Update.ToolCallUpdate; u != nil && string(u.ToolCallId) == call {
			status, _ := u.Status.Value()
			shown = append(shown, string(status)+": "+toolText(u))
		}
		if u := n.Update.Notice; u != nil {
			notices = append(notices, u.Title)
		}
	}
	if want := []string{"failed: " + mayHaveRunShown + "\n" + recorded}; !slices.Equal(shown, want) {
		t.Fatalf("the may_have_run call showed as %q, want %q", shown, want)
	}
	if want := []string{"Turn ended: cost_limit"}; !slices.Equal(notices, want) {
		t.Fatalf("a client with session.notices got the notices %q, want %q", notices, want)
	}
	if text := r.stockLoad(t, stockCaps{}, sid).agentText(sid); !strings.Contains(text, "[Turn ended: cost_limit]") {
		t.Fatalf("a client without session.notices got the agent text %q, want the cost_limit turn", text)
	}

	compacted := r.stockSession(t, c)
	c.prompt(compacted, "e2e-projection-compact: one turn.", "").wait(t, time.Minute)
	if resp := slash(t, c, compacted, "/compact new_window"); resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("/compact new_window answered %s, want end_turn", resp.StopReason)
	}
	evs := r.events(compacted)
	requested, failures := ofKind(evs, event.KindCompactRequested), ofKind(evs, event.KindCompactionFailed)
	if len(requested) != 1 || len(failures) != 1 || failures[0].Seq < requested[0].Seq {
		t.Fatalf("the log holds %d compact requests and %d compaction failures, want one failure after one request", len(requested), len(failures))
	}
	const want = `new_window: this release does not run the compaction method "new_window"`
	if seq, kind, reason := compactReply(t, c.client, compacted); seq != failures[0].Seq || kind != string(event.KindCompactionFailed) || reason != want {
		t.Fatalf("/compact new_window replied %s at seq %d with %q, want the failure at seq %d with %q", kind, seq, reason, failures[0].Seq, want)
	}
	entities := compactionUpdates(notificationsOf(r.stockLoad(t, stockCaps{compaction: true}, compacted).client, compacted))
	if len(entities) != 1 || entities[0].CompactionId != acp.CompactionId(fmt.Sprintf("cfail-%d", failures[0].Seq)) || entities[0].Status != acp.CompactionStatusFailed {
		t.Fatalf("session/load sent the compaction entities %+v, want one failed cfail-%d", entities, failures[0].Seq)
	}
	if got, _ := entities[0].Error.Value(); got != want {
		t.Fatalf("the failed compaction's error is %q, want %q", got, want)
	}
	if text := r.stockLoad(t, stockCaps{}, compacted).agentText(compacted); !strings.Contains(text, "[Compaction failed: "+want+"]") {
		t.Fatalf("a client without session.compaction got the agent text %q, want the failure %q", text, want)
	}
}

func projectionBigOutput(t *testing.T, r *rig) {
	c := r.dialStock(t, stockCaps{})
	sid := r.stockSession(t, c)
	c.prompt(sid, "e2e-projection-big-output: print one long line.", "").wait(t, 2*time.Minute)
	evs := r.events(sid)
	plans := ofKind(evs, event.KindToolPlanned)
	if len(plans) != 1 {
		t.Fatalf("the turn planned %d calls, want one", len(plans))
	}
	callID := decode[event.ToolPlanned](t, plans[0]).CallID
	_, result, ok := resultOf(t, evs, callID)
	if !ok || strings.Count(resultText(result), "x") < 16<<10 {
		t.Fatalf("the call %s kept %d bytes of output, want at least 16 KiB of its long line", callID, len(resultText(result)))
	}
	from := event.SessionActor(uuid.New())
	long := strings.Repeat("é\"<\u2028y", 25<<10)
	seq := r.legionInput(t, sid, from, event.SourceEnvoy, "projection-long-envoy", long)
	loader := r.stockLoad(t, stockCaps{}, sid)
	if got := loader.frames.biggest(); got > projectionChunkCap {
		t.Fatalf("the largest frame is %d bytes, want at most %d", got, projectionChunkCap)
	}
	var shown string
	for _, n := range notificationsOf(loader.client, sid) {
		if u := n.Update.ToolCallUpdate; u != nil && string(u.ToolCallId) == callID {
			if _, ok := u.Content.Value(); ok {
				shown = toolText(u)
			}
		}
	}
	if shown != resultText(result) {
		t.Fatalf("the client shows %d bytes of the call's output, want the result's %d", len(shown), len(resultText(result)))
	}
	chunks, text := userMessage(loader.client, sid, fmt.Sprintf("input-%d", seq))
	if want := "[Envoy message from " + from.String() + "]\n" + long; len(chunks) < 5 || text != want {
		t.Fatalf("the long input arrived in %d chunks of one message id, %d bytes; want at least 5 chunks joining to %d bytes", len(chunks), len(text), len(want))
	}
}

func projectionCommands(t *testing.T, r *rig) {
	c := r.dialStock(t, stockCaps{})
	sid := r.stockSession(t, c)
	listed := func(cl *client) bool {
		for _, n := range notificationsOf(cl, sid) {
			if u := n.Update.AvailableCommandsUpdate; u != nil {
				var names []string
				for _, cmd := range u.AvailableCommands {
					names = append(names, cmd.Name)
				}
				return slices.Equal(names, []string{"compact", "state", "history"})
			}
		}
		return false
	}
	testwait.Eventually(t, "available_commands_update after session/new", func() bool { return listed(c.client) })
	c.prompt(sid, "e2e-projection-commands: one turn.", "").wait(t, time.Minute)
	inputs := len(ofKind(r.events(sid), event.KindInput))
	if resp := slash(t, c, sid, "/compact"); resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("/compact answered %s, want end_turn", resp.StopReason)
	}
	evs := r.events(sid)
	requested := ofKind(evs, event.KindCompactRequested)
	if len(requested) != 1 || len(ofKind(evs, event.KindInput)) != inputs {
		t.Fatalf("/compact left %d compact requests and %d inputs (from %d), want one request and no input", len(requested), len(ofKind(evs, event.KindInput)), inputs)
	}
	first := slices.IndexFunc(evs, func(ev event.Event) bool {
		return ev.Seq > requested[0].Seq && (ev.Kind == event.KindCheckpoint || ev.Kind == event.KindCompactionFailed)
	})
	if seq, kind, _ := compactReply(t, c.client, sid); first < 0 || seq != evs[first].Seq || kind != string(evs[first].Kind) {
		t.Fatalf("/compact replied with the outcome %s at seq %d, want the first checkpoint or compaction_failed after seq %d", kind, seq, requested[0].Seq)
	}
	if resp := slash(t, c, sid, "/state"); resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("/state answered %s, want end_turn", resp.StopReason)
	}
	var states int
	for _, n := range notificationsOf(c.client, sid) {
		if u := n.Update.AgentMessageChunk; u != nil && u.Content.Text != nil && strings.Contains(u.Content.Text.Text, `"sessionId": "`+sid.String()+`"`) {
			states++
			var seq int64
			if err := n.Meta.Get(legionacp.KeySeq, &seq); err == nil && seq != 0 {
				t.Fatalf("the /state reply carries %s %d, the seq of a logged event", legionacp.KeySeq, seq)
			}
		}
	}
	if states != 1 {
		t.Fatalf("/state answered with %d agent messages naming the session, want one", states)
	}
	if resp := slash(t, c, sid, "/history 1 3"); resp.StopReason != acp.StopReasonEndTurn || !strings.Contains(c.agentText(sid), `"events": [`) {
		t.Fatalf("/history answered %s, want end_turn and the events", resp.StopReason)
	}
	if !listed(r.stockLoad(t, stockCaps{}, sid).client) {
		t.Fatal("session/load sent no available_commands_update listing compact, state and history")
	}
}

func toolText(u *acp.SessionToolCallUpdate) string {
	content, _ := u.Content.Value()
	var parts []string
	for _, item := range content {
		if item.Content != nil && item.Content.Content.Text != nil {
			parts = append(parts, item.Content.Content.Text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

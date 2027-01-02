package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// A driver in the same process streams a tool call's arguments while the model writes them. The
// client sees each snapshot as a tool_call_update that names the call and its tool and carries the
// arguments so far as rawInput, placed at the call's turn and step, and sees every snapshot before
// the call's committed tool_call, also one handed over just before the reply commits. Snapshots
// are live only: the log holds none of them, and a client that loads the session afterwards is
// replayed the committed tool_call with the final arguments and no snapshot. Controls: a gateway
// that drops the snapshots sends the client none; a gateway that stores them replays them.
func TestToolInputStreamsLive(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	head, err := r.log.Load(r.ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	ws := head.Head.Spec.Workspace
	incarnation, err := r.log.RegisterExecutor(r.ctx, sessionlog.Executor{
		ID: ws.ExecutorID, URL: "http://127.0.0.1:1", Token: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshots := []string{`{}`, `{"command":"ls -"}`, `{"command":"ls -la"}`}
	final := snapshots[len(snapshots)-1]
	p := c.prompt(sid, "list files", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	for i, snapshot := range snapshots[:len(snapshots)-1] {
		r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(snapshot))
		c.waitUntil(fmt.Sprintf("snapshot %d as a tool_call_update", i+1), func() bool { return len(liveInputs(c, sid)) == i+1 })
	}
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(final))
	r.reply(sid, 1, 1, "Let me look.")
	r.write(sid, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: json.RawMessage(final), Placement: event.PlacementExecutor}))
	r.write(sid, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: "call-1", ExecutorID: ws.ExecutorID, WorkspaceDir: ws.Dir, ExecutorIncarnation: incarnation.String(), PID: 7, PGID: 7,
	}))
	r.write(sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "call-1", Status: event.StatusOK, Result: event.TextResult("a.txt\n", false)}))
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	c.waitUntil("the tool call's result", func() bool {
		for _, n := range c.notifications() {
			if u := n.Update.ToolCallUpdate; u != nil {
				if status, _ := u.Status.Value(); status == acp.ToolCallStatusCompleted {
					return true
				}
			}
		}
		return false
	})

	committed := slices.IndexFunc(c.notifications(), func(n acp.SessionNotification) bool {
		return n.Update.ToolCall != nil && n.Update.ToolCall.ToolCallId == "call-1"
	})
	if committed < 0 {
		t.Fatal("the client never got the call's committed tool_call")
	}
	got := liveInputs(c, sid)
	if len(got) != len(snapshots) {
		t.Fatalf("the client got %d snapshots %+v, want the driver's %d", len(got), got, len(snapshots))
	}
	for i, in := range got {
		if in.callID != "call-1" || in.name != "bash" || in.title != "bash" || in.kind != acp.ToolKindExecute || in.rawInput != snapshots[i] {
			t.Errorf("snapshot %d reached the client as %+v, want call-1's bash arguments %s", i+1, in, snapshots[i])
		}
		if in.delta.Turn != 1 || in.delta.Step != 1 || in.delta.After < seq || in.delta.Failed || in.delta.WaitUntil != nil {
			t.Errorf("snapshot %d is placed at %+v, want turn 1, step 1, after the prompt's input %d", i+1, in.delta, seq)
		}
		if in.at > committed {
			t.Errorf("snapshot %d came after the call's committed tool_call", i+1)
		}
	}

	evs, err := r.log.Range(r.ctx, sid, 1, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if holdsPartial(ev.Body) {
			t.Errorf("the log's %s event at seq %d holds a snapshot: %s", ev.Kind, ev.Seq, ev.Body)
		}
	}
	reader := r.dialStdio()
	reader.initialize()
	if _, err := reader.conn.LoadSession(reader.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	if replayed := liveInputs(reader, sid); len(replayed) != 0 {
		t.Errorf("session/load replayed %d snapshots %+v, want none", len(replayed), replayed)
	}
	var starts []string
	for _, n := range reader.notifications() {
		wire, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		if holdsPartial(wire) {
			t.Errorf("session/load replayed a snapshot: %s", wire)
		}
		if u := n.Update.ToolCall; u != nil {
			starts = append(starts, string(u.ToolCallId)+" "+string(u.RawInput))
		}
	}
	if want := []string{"call-1 " + final}; !slices.Equal(starts, want) {
		t.Errorf("session/load replayed the tool calls %q, want %q", starts, want)
	}
}

// holdsPartial says whether b holds the partial snapshot of TestToolInputStreamsLive, as JSON or
// as text inside JSON.
func holdsPartial(b []byte) bool {
	return bytes.Contains(b, []byte(`ls -"`)) || bytes.Contains(b, []byte(`ls -\"`))
}

// liveInput is a tool_call_update that carried rawInput, and its place among the client's
// notifications.
type liveInput struct {
	callID, name, title string
	kind                acp.ToolKind
	rawInput            string
	delta               legionacp.Delta
	at                  int
}

func liveInputs(c *client, sid uuid.UUID) []liveInput {
	var out []liveInput
	for i, n := range c.notifications() {
		u := n.Update.ToolCallUpdate
		if string(n.SessionId) != sid.String() || u == nil {
			continue
		}
		raw, ok := u.RawInput.Value()
		if !ok {
			continue
		}
		in := liveInput{callID: string(u.ToolCallId), rawInput: string(raw), at: i}
		in.name, _ = u.Name.Value()
		in.title, _ = u.Title.Value()
		in.kind, _ = u.Kind.Value()
		_ = n.Meta.Get(legionacp.KeyDelta, &in.delta)
		out = append(out, in)
	}
	return out
}

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A driver in the same process streams a tool call's arguments while the model writes them. The
// client sees each snapshot as a tool_call_update that names the call and its tool and carries the
// arguments so far as rawInput, placed at the call's turn and step after the prompt's input, and
// sees every snapshot before the call's committed tool_call: also the last one, which is still
// queued for a client the gateway cannot write to when the reply and the tool call commit.
// Snapshots are live only: the log holds none of them, in an event's body or its raw bytes, and a
// client that loads the session afterwards is replayed the committed tool_call with the final
// arguments and no snapshot. Controls: a gateway that drops the snapshots sends the client none; a
// gateway that stores them replays them; a gateway that sends the reply's events before the live
// updates queued for its step sends the last snapshot after the tool_call.
func TestToolInputStreamsLive(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c, out := dialGated(r)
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
	s := streamOf(t, r.g, sid)
	testwait.Eventually(t, "the stream to read the prompt's input", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.next > seq
	})
	r.startTurn(sid, 1, seq)
	for i, snapshot := range snapshots[:len(snapshots)-1] {
		r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(snapshot))
		c.waitUntil(fmt.Sprintf("snapshot %d as a tool_call_update", i+1), func() bool { return len(liveInputs(c, sid)) == i+1 })
	}
	out.pause()
	r.g.Delta(sid, 1, 1, false, "Let me look.")
	testwait.Eventually(t, "the stream to take the reply's text to send", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.queued) == 0
	})
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(final))
	r.reply(sid, 1, 1, "Let me look.")
	r.write(sid, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: json.RawMessage(final), Placement: event.PlacementExecutor}))
	testwait.Eventually(t, "the stream to be told of the reply's commit", func() bool { return len(s.kick) == 1 })
	out.resume()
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
		if holdsPartial(ev.Body) || holdsPartial(ev.Raw) {
			t.Errorf("the log's %s event at seq %d holds a snapshot: %s %s", ev.Kind, ev.Seq, ev.Body, ev.Raw)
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

// Tool call snapshots have a buffer of their own: a slow client with a snapshot near the buffer's
// size queued still gets the reply's text. A newer snapshot of the call replaces the queued one
// when the connection has room for the difference, though it has no room for the whole snapshot.
// Controls: snapshots that share the text's buffer drop the text; a replacement that reserves the
// whole snapshot closes the connection.
func TestToolInputSnapshotsKeepTheirOwnBuffer(t *testing.T) {
	snapshot := func(n int) live {
		return live{turn: 1, step: 1, call: &liveCall{id: "call-1", name: "write", rawInput: json.RawMessage(`"` + strings.Repeat("a", n) + `"`)}}
	}
	s := newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1)
	s.offerLive(snapshot(900 << 10))
	s.offerLive(live{turn: 1, step: 1, text: strings.Repeat("b", 200<<10)})
	if queued := s.takeLive(); len(queued) != 2 || s.dropped[step{1, 1}] || len(queued[1].text) != 200<<10 {
		t.Fatalf("the reply's text was dropped behind a queued snapshot: %d queued, dropped %v", len(queued), s.dropped)
	}

	c := newConn(t.Context(), nil, nil, event.Actor{})
	s = newStream(c, uuid.Nil, 1)
	s.offerLive(snapshot(600 << 10))
	c.liveBytes.Store(liveConnectionBytes - 200<<10)
	s.offerLive(snapshot(650 << 10))
	if err := context.Cause(c.ctx); err != nil {
		t.Fatalf("replacing a queued snapshot closed the connection: %v", err)
	}
	if queued := s.takeLive(); len(queued) != 1 || len(queued[0].call.rawInput) != 650<<10+2 {
		t.Fatalf("the newer snapshot did not replace the queued one: %d queued", len(queued))
	}
}

func holdsPartial(b []byte) bool {
	return bytes.Contains(b, []byte(`ls -"`)) || bytes.Contains(b, []byte(`ls -\"`))
}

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

type gatedWriter struct {
	w    io.Writer
	mu   sync.Mutex
	gate chan struct{}
}

func (g *gatedWriter) Write(b []byte) (int, error) {
	g.mu.Lock()
	gate := g.gate
	g.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return g.w.Write(b)
}

func (g *gatedWriter) pause() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gate == nil {
		g.gate = make(chan struct{})
	}
}

func (g *gatedWriter) resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gate != nil {
		close(g.gate)
		g.gate = nil
	}
}

func dialGated(r *rig) (*client, *gatedWriter) {
	r.t.Helper()
	agentEnd, clientEnd := net.Pipe()
	out := &gatedWriter{w: agentEnd}
	go func() { _ = r.g.ServeStdio(r.ctx, agentEnd, out) }()
	r.t.Cleanup(func() { out.resume(); _ = clientEnd.Close(); _ = agentEnd.Close() })
	return newClient(r.t, r.ctx, clientEnd), out
}

func streamOf(t *testing.T, g *Gateway, sid uuid.UUID) *stream {
	t.Helper()
	return testwait.Until(t, "the connection's stream of the session", func() (*stream, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for s := range g.streams[sid] {
			return s, true
		}
		return nil, false
	})
}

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

// A driver in the same process streams a tool call's arguments while the model writes them, and a
// strict client, which refuses a tool_call_update for an id it has not seen as a tool_call, refuses
// none. The client's first snapshot of the call is a pending tool_call that names the call and its
// tool and carries the arguments so far as rawInput, and each later snapshot a tool_call_update
// with rawInput, all placed at the call's turn and step after the prompt's input. When the call
// commits, that client gets one tool_call_update with all the call's fields and the final
// arguments, after every snapshot: also the last one, which is still queued for a client the
// gateway cannot write to when the reply and the tool call commit, and which the driver's buffer no
// longer holds. A client that connected after the snapshots and before the commit gets the call as
// its one tool_call. Snapshots are live only: the log holds none of them, in an event's body or its
// raw bytes, and a client that loads the session afterwards is replayed the committed tool_call
// with the final arguments and no snapshot. Controls: a gateway that drops the snapshots sends the
// client none; one that sends every snapshot as a tool_call_update is refused; one that sends the
// committed call as an update to every connection is refused by the late client; a gateway that
// stores snapshots replays them; one that sends the reply's events before the live updates queued
// for its step sends the last snapshot after the committed call.
func TestToolInputStreamsLive(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c, out := dialGated(r)
	c.beStrict()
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
		c.waitUntil(fmt.Sprintf("snapshot %d", i+1), func() bool { return len(liveInputs(c, sid)) == i+1 })
	}
	out.pause()
	r.g.Delta(sid, 1, 1, false, "Let me look.")
	testwait.Eventually(t, "the stream to take the reply's text to send", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.queued) == 0
	})
	buffer := []byte(final)
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", buffer)
	copy(buffer, `{"command":"rm -rf"}`)
	late := r.dialStdio()
	late.beStrict()
	late.initialize()
	if _, err := late.conn.LoadSession(late.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	r.write(sid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, Provider: "test", API: "test", Model: "test-model",
		Items: []event.Item{
			{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: "Let me look."}}},
			{Type: event.ItemFunctionCall, CallID: "call-1", Name: "bash", Arguments: final},
		},
	}))
	r.write(sid, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: json.RawMessage(final), Placement: event.PlacementExecutor}))
	testwait.Eventually(t, "the stream to be told of the reply's commit", func() bool { return len(s.kick) == 1 })
	out.resume()
	r.write(sid, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: "call-1", ExecutorID: ws.ExecutorID, WorkspaceDir: ws.Dir, ExecutorIncarnation: incarnation.String(), PID: 7, PGID: 7,
	}))
	r.write(sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "call-1", Status: event.StatusOK, Result: event.TextResult("a.txt\n", false)}))
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	for _, cl := range []*client{c, late} {
		cl.waitUntil("the tool call's result", func() bool {
			for _, n := range cl.notifications() {
				if u := n.Update.ToolCallUpdate; u != nil {
					if status, _ := u.Status.Value(); status == acp.ToolCallStatusCompleted {
						return true
					}
				}
			}
			return false
		})
	}

	for name, cl := range map[string]*client{"the drafting client": c, "the late client": late} {
		if refused := cl.rejections(); len(refused) != 0 {
			t.Errorf("%s refused tool_call_updates for %q, which it never saw as a tool_call", name, refused)
		}
		if ended := endedDrafts(cl, sid); len(ended) != 0 {
			t.Errorf("%s was told the committed call failed: %q", name, ended)
		}
	}
	starts, commits := committedForms(c, sid, "call-1")
	if len(starts) != 0 || len(commits) != 1 {
		t.Fatalf("the drafting client got the committed call as %d tool_calls and %d updates, want one update", len(starts), len(commits))
	}
	commit := commits[0].Update.ToolCallUpdate
	status, _ := commit.Status.Value()
	title, _ := commit.Title.Value()
	name, _ := commit.Name.Value()
	kind, _ := commit.Kind.Value()
	rawInput, _ := commit.RawInput.Value()
	if status != acp.ToolCallStatusPending || title != "bash" || name != "bash" || kind != acp.ToolKindExecute || string(rawInput) != final {
		t.Errorf("the committed update is status %q, title %q, name %q, kind %q, rawInput %s; want a pending bash call with the arguments %s", status, title, name, kind, rawInput, final)
	}
	committed := slices.IndexFunc(c.notifications(), func(n acp.SessionNotification) bool { return n.Update.ToolCallUpdate == commit })
	got := liveInputs(c, sid)
	if len(got) != len(snapshots) {
		t.Fatalf("the client got %d snapshots %+v, want the driver's %d", len(got), got, len(snapshots))
	}
	for i, in := range got {
		if in.callID != "call-1" || in.rawInput != snapshots[i] {
			t.Errorf("snapshot %d reached the client as %+v, want call-1's arguments %s", i+1, in, snapshots[i])
		}
		first := in.start && in.status == acp.ToolCallStatusPending && in.name == "bash" && in.title == "bash" && in.kind == acp.ToolKindExecute
		later := !in.start && in.status == "" && in.name == "" && in.title == "" && in.kind == ""
		if i == 0 && !first || i > 0 && !later {
			t.Errorf("snapshot %d reached the client as %+v, want the first as a pending bash tool_call and the rest as updates of rawInput alone", i+1, in)
		}
		if in.delta.Turn != 1 || in.delta.Step != 1 || in.delta.After < seq || in.delta.Failed || in.delta.WaitUntil != nil {
			t.Errorf("snapshot %d is placed at %+v, want turn 1, step 1, after the prompt's input %d", i+1, in.delta, seq)
		}
		if in.at > committed {
			t.Errorf("snapshot %d came after the call's committed update", i+1)
		}
	}
	if drafts := liveInputs(late, sid); len(drafts) != 0 {
		t.Errorf("the late client got snapshots %+v, want none", drafts)
	}
	starts, commits = committedForms(late, sid, "call-1")
	if len(starts) != 1 || len(commits) != 0 || string(starts[0].Update.ToolCall.RawInput) != final {
		t.Errorf("the late client got the committed call as tool_calls %+v and updates %+v, want one tool_call with the arguments %s", starts, commits, final)
	}

	evs, err := r.log.Range(r.ctx, sid, 1, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		raw, err := r.log.Raw(r.ctx, sid, ev.Seq)
		if err != nil {
			t.Fatal(err)
		}
		if holdsPartial(ev.Body) || holdsPartial(raw) {
			t.Errorf("the log's %s event at seq %d holds a snapshot: %s %s", ev.Kind, ev.Seq, ev.Body, raw)
		}
	}
	reader := r.dialStdio()
	reader.beStrict()
	reader.initialize()
	if _, err := reader.conn.LoadSession(reader.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	if replayed := liveInputs(reader, sid); len(replayed) != 0 {
		t.Errorf("session/load replayed %d snapshots %+v, want none", len(replayed), replayed)
	}
	var replayed []string
	for _, n := range reader.notifications() {
		wire, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		if holdsPartial(wire) {
			t.Errorf("session/load replayed a snapshot: %s", wire)
		}
		if form, ok := toolForm(n.Update); ok {
			replayed = append(replayed, form)
		}
	}
	if want := []string{"tool_call call-1 pending bash bash execute " + final, "tool_call_update call-1 in_progress ", "tool_call_update call-1 completed "}; !slices.Equal(replayed, want) {
		t.Errorf("session/load replayed the tool notifications %q, want %q", replayed, want)
	}
	if refused := reader.rejections(); len(refused) != 0 {
		t.Errorf("session/load sent tool_call_updates for %q, which it never sent as a tool_call", refused)
	}
}

// A snapshot of a call that never commits ends with a tool_call_update with status failed: when
// the reply commits without the call, as after an attempt that failed part way, or with the call
// answered in the reply, as for a call the agent refused, whose refusal the update carries; and
// when the turn ends, for a call the reply holds that the turn never planned. A call that commits
// is not ended, and a strict client refuses no update. Control: a gateway that never ends a
// snapshot leaves the client with calls that stay pending.
func TestDraftsThatNeverCommitEndFailed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.beStrict()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "do four things", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	args := `{"command":"true"}`
	ids := []string{"call-1", "call-2", "call-3", "call-4"}
	for _, id := range ids {
		r.g.ToolInput(sid, 1, 1, id, "bash", json.RawMessage(args))
	}
	c.waitUntil("a snapshot of each call", func() bool { return len(liveInputs(c, sid)) == len(ids) })
	call := func(id string) event.Item {
		return event.Item{Type: event.ItemFunctionCall, CallID: id, Name: "bash", Arguments: args}
	}
	r.write(sid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, Provider: "test", API: "test", Model: "test-model",
		Items: []event.Item{call("call-1"), call("call-3"), call("call-4"),
			{Type: event.ItemFunctionCallOutput, CallID: "call-3", Output: event.Parts{{Type: "input_text", Text: "no tool is named bash here"}}}},
	}), mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: json.RawMessage(args), Placement: event.PlacementExecutor}))
	c.waitUntil("call-1's committed update", func() bool {
		_, commits := committedForms(c, sid, "call-1")
		return len(commits) == 1
	})
	ended := endedDrafts(c, sid)
	if len(ended) != 2 || len(ended["call-2"]) != 1 || len(ended["call-3"]) != 1 || !strings.Contains(ended["call-3"][0], "no tool is named bash here") {
		t.Errorf("after the reply, the client was told of the failed calls %q, want call-2 once and call-3 once with its refusal", ended)
	}
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	c.waitUntil("call-4 to end", func() bool { return len(endedDrafts(c, sid)["call-4"]) != 0 })
	ended = endedDrafts(c, sid)
	if len(ended) != 3 || len(ended["call-4"]) != 1 || len(ended["call-1"]) != 0 {
		t.Errorf("after the turn, the client was told of the failed calls %q, want call-2, call-3 and call-4 once each and never call-1", ended)
	}
	if refused := c.rejections(); len(refused) != 0 {
		t.Errorf("the client refused tool_call_updates for %q, which it never saw as a tool_call", refused)
	}
	s := streamOf(t, r.g, sid)
	s.mu.Lock()
	left := len(s.announced)
	s.mu.Unlock()
	if left != 0 {
		t.Errorf("the stream still holds %d drafted calls after the turn ended", left)
	}
}

// A turn that ends with no reply, as a cancelled turn can, leaves no draft pending: a call shown
// before the end is closed as failed, a draft still queued for a client the gateway cannot write
// to when the turn ends is never shown, and a draft offered for the turn after its end is refused.
// Control: a gateway that shows a queued draft after its turn ended leaves that call pending.
func TestDraftsOfAnEndedTurnAreNotShown(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c, out := dialGated(r)
	c.beStrict()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "start work", "d-1")
	seq := r.waitInput(sid, "d-1")
	s := streamOf(t, r.g, sid)
	testwait.Eventually(t, "the stream to read the prompt's input", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.next > seq
	})
	r.startTurn(sid, 1, seq)
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(`{"command":"ls"}`))
	c.waitUntil("call-1's draft", func() bool { return len(liveInputs(c, sid)) == 1 })
	out.pause()
	r.g.Delta(sid, 1, 1, false, "Let me look.")
	testwait.Eventually(t, "the stream to take the reply's text to send", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.queued) == 0
	})
	r.g.ToolInput(sid, 1, 1, "call-2", "bash", json.RawMessage(`{"command":"pwd"}`))
	r.endTurn(sid, 1, event.CodeCancelled, seq)
	testwait.Eventually(t, "the stream to be told of the turn's end", func() bool { return len(s.kick) == 1 })
	out.resume()
	p.wait(t)
	r.g.ToolInput(sid, 1, 1, "call-3", "bash", json.RawMessage(`{"command":"id"}`))
	r.g.Delta(sid, 1, 1, false, " Done.")
	c.waitUntil("the text sent after the last draft", func() bool {
		return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "Done.")
	})
	var shown []string
	for _, in := range liveInputs(c, sid) {
		shown = append(shown, in.callID)
	}
	if !slices.Equal(shown, []string{"call-1"}) {
		t.Errorf("the client was shown drafts of %q, want call-1's alone", shown)
	}
	if ended := endedDrafts(c, sid); len(ended) != 1 || len(ended["call-1"]) != 1 {
		t.Errorf("the client was told of the failed calls %q, want call-1 once", ended)
	}
	if refused := c.rejections(); len(refused) != 0 {
		t.Errorf("the client refused tool_call_updates for %q, which it never saw as a tool_call", refused)
	}
}

// The stored events of a session whose calls streamed drafts project, through callUpdate, the
// conversion that session/load and a viewer of the log share, as one full tool_call for each
// committed call and nothing of a draft: no tool_call of a call that never committed, no update of
// a draft's rawInput, and no failed close. Drafts and their ends go to the live connection alone.
// Control: a conversion that gives a planned call the draft's update form projects no tool_call.
func TestStoredEventsProjectNoDrafts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "list files", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	final := `{"command":"ls -la"}`
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(`{"command":"ls"}`))
	c.waitUntil("call-1's first draft", func() bool { return len(liveInputs(c, sid)) == 1 })
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", json.RawMessage(final))
	r.g.ToolInput(sid, 1, 1, "call-2", "bash", json.RawMessage(`{"command":"rm"}`))
	c.waitUntil("the drafts of both calls", func() bool { return len(liveInputs(c, sid)) == 3 })
	r.write(sid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, Provider: "test", API: "test", Model: "test-model",
		Items: []event.Item{{Type: event.ItemFunctionCall, CallID: "call-1", Name: "bash", Arguments: final}},
	}), mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: json.RawMessage(final), Placement: event.PlacementExecutor}))
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	c.waitUntil("call-2's draft to end failed", func() bool { return len(endedDrafts(c, sid)["call-2"]) != 0 })

	evs, err := r.log.Range(r.ctx, sid, 1, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	var projected []string
	for _, ev := range evs {
		if u, ok := callUpdate(ev); ok {
			if form, ok := toolForm(u); ok {
				projected = append(projected, form)
			}
		}
	}
	if want := []string{"tool_call call-1 pending bash bash execute " + final}; !slices.Equal(projected, want) {
		t.Errorf("the stored events project as %q, want %q", projected, want)
	}
}

// A snapshot's rawInput, as a client gets it, is what the committed call's projection gives the
// same arguments, with a secret in them: the harness masks secrets in tool output only, not in a
// call's input, and a snapshot takes no path of its own. So it is for a call's first snapshot, a
// pending tool_call, for a later one, a tool_call_update, and for the committed call's update.
// Control: snapshots with a projection of their own, such as the arguments as a JSON string, differ.
func TestDraftsShareTheCommittedCallsProjection(t *testing.T) {
	t.Parallel()
	const secret = "test-only-secret-7f3a9c2e"
	partial := json.RawMessage(`{"command":"curl -H 'Authorization: Bearer ` + secret + `'"}`)
	args := json.RawMessage(`{"command":"curl -H 'Authorization: Bearer ` + secret + `' https://api.example.test/v1"}`)
	projection := func(args json.RawMessage) string {
		u, ok := callUpdate(mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: args, Placement: event.PlacementExecutor}))
		if !ok || u.ToolCall == nil || !strings.Contains(string(u.ToolCall.RawInput), secret) {
			t.Fatalf("the committed call projects as %+v, want a tool_call with the arguments as they are", u)
		}
		return string(u.ToolCall.RawInput)
	}
	r := newRig(t)
	c := r.dialStdio()
	c.beStrict()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "call the api", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", partial)
	c.waitUntil("the first snapshot", func() bool { return len(liveInputs(c, sid)) == 1 })
	r.g.ToolInput(sid, 1, 1, "call-1", "bash", args)
	c.waitUntil("the later snapshot", func() bool { return len(liveInputs(c, sid)) == 2 })
	r.write(sid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, Provider: "test", API: "test", Model: "test-model",
		Items: []event.Item{{Type: event.ItemFunctionCall, CallID: "call-1", Name: "bash", Arguments: string(args)}},
	}), mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: args, Placement: event.PlacementExecutor}))
	c.waitUntil("the committed update", func() bool {
		_, commits := committedForms(c, sid, "call-1")
		return len(commits) == 1
	})
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	got := map[string]string{}
	for i, in := range liveInputs(c, sid) {
		got[[]string{"first snapshot", "later snapshot"}[min(i, 1)]] = in.rawInput
	}
	_, commits := committedForms(c, sid, "call-1")
	raw, _ := commits[0].Update.ToolCallUpdate.RawInput.Value()
	got["committed update"] = string(raw)
	want := map[string]string{"first snapshot": projection(partial), "later snapshot": projection(args), "committed update": projection(args)}
	for _, form := range []string{"first snapshot", "later snapshot", "committed update"} {
		if got[form] != want[form] {
			t.Errorf("the %s's rawInput is %s, want the committed call's projection %s", form, got[form], want[form])
		}
	}
}

// Tool call snapshots have a buffer of their own: a slow client with a snapshot near the buffer's
// size queued still gets the reply's text. A newer snapshot of the call replaces the queued one
// when the connection's share for snapshots has room for the difference, though it has no room
// for the whole snapshot. A snapshot past the buffer is dropped, also the first, and so is one
// past the connection's share, which leaves the connection open and its text flowing. Controls:
// snapshots that share the text's buffer drop the text; a replacement that reserves the whole
// snapshot leaves the old one queued; a first snapshot let past the buffer is queued; a share that
// closes the connection when full closes it.
func TestToolInputSnapshotsKeepTheirOwnBuffer(t *testing.T) {
	snapshot := func(n int) live {
		return live{turn: 1, step: 1, call: &liveCall{id: "call-1", name: "write", rawInput: json.RawMessage(`"` + strings.Repeat("a", n) + `"`)}}
	}
	text := live{turn: 1, step: 1, text: strings.Repeat("b", 200<<10)}
	s := newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1)
	s.offerLive(snapshot(900 << 10))
	s.offerLive(text)
	if queued := s.takeLive(); len(queued) != 2 || s.dropped[step{1, 1}] || len(queued[1].text) != 200<<10 {
		t.Errorf("the reply's text was dropped behind a queued snapshot: %d queued, dropped %v", len(queued), s.dropped)
	}

	c := newConn(t.Context(), nil, nil, event.Actor{})
	s = newStream(c, uuid.Nil, 1)
	s.offerLive(snapshot(600 << 10))
	c.draftBytes.Store(draftConnectionBytes - 200<<10)
	s.offerLive(snapshot(650 << 10))
	if err := context.Cause(c.ctx); err != nil {
		t.Errorf("replacing a queued snapshot closed the connection: %v", err)
	}
	if queued := s.takeLive(); len(queued) != 1 || len(queued[0].call.rawInput) != 650<<10+2 {
		t.Errorf("the newer snapshot did not replace the queued one: %d queued", len(queued))
	}

	s = newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1)
	s.offerLive(snapshot(liveBufferBytes))
	if queued := s.takeLive(); len(queued) != 0 {
		t.Errorf("a first snapshot past the buffer was queued: %d queued", len(queued))
	}

	c = newConn(t.Context(), nil, nil, event.Actor{})
	s = newStream(c, uuid.Nil, 1)
	c.draftBytes.Store(draftConnectionBytes - 100<<10)
	s.offerLive(snapshot(200 << 10))
	if err := context.Cause(c.ctx); err != nil {
		t.Errorf("a snapshot past the connection's share closed the connection: %v", err)
	}
	s.offerLive(text)
	if queued := s.takeLive(); len(queued) != 1 || queued[0].call != nil || len(queued[0].text) != 200<<10 {
		t.Errorf("with the connection's share for snapshots full, %d updates were queued, want the text alone", len(queued))
	}
}

func holdsPartial(b []byte) bool {
	return bytes.Contains(b, []byte(`ls -"`)) || bytes.Contains(b, []byte(`ls -\"`))
}

type liveInput struct {
	callID, name, title string
	kind                acp.ToolKind
	status              acp.ToolCallStatus
	start               bool
	rawInput            string
	delta               legionacp.Delta
	at                  int
}

func liveInputs(c *client, sid uuid.UUID) []liveInput {
	var out []liveInput
	for i, n := range c.notifications() {
		in := liveInput{at: i}
		if string(n.SessionId) != sid.String() || n.Meta.Get(legionacp.KeyDelta, &in.delta) != nil {
			continue
		}
		switch u := n.Update; {
		case u.ToolCall != nil && u.ToolCall.RawInput != nil:
			in.start, in.callID, in.rawInput = true, string(u.ToolCall.ToolCallId), string(u.ToolCall.RawInput)
			in.title, in.kind, in.status = u.ToolCall.Title, u.ToolCall.Kind, u.ToolCall.Status
			if u.ToolCall.Name != nil {
				in.name = *u.ToolCall.Name
			}
		case u.ToolCallUpdate != nil:
			raw, ok := u.ToolCallUpdate.RawInput.Value()
			if !ok {
				continue
			}
			in.callID, in.rawInput = string(u.ToolCallUpdate.ToolCallId), string(raw)
			in.name, _ = u.ToolCallUpdate.Name.Value()
			in.title, _ = u.ToolCallUpdate.Title.Value()
			in.kind, _ = u.ToolCallUpdate.Kind.Value()
			in.status, _ = u.ToolCallUpdate.Status.Value()
		default:
			continue
		}
		out = append(out, in)
	}
	return out
}

func committedForms(c *client, sid uuid.UUID, id string) (starts, updates []acp.SessionNotification) {
	for _, n := range c.notifications() {
		var seq int64
		if string(n.SessionId) != sid.String() || n.Meta.Get(legionacp.KeySeq, &seq) != nil {
			continue
		}
		if u := n.Update.ToolCall; u != nil && string(u.ToolCallId) == id {
			starts = append(starts, n)
		}
		if u := n.Update.ToolCallUpdate; u != nil && string(u.ToolCallId) == id {
			if _, titled := u.Title.Value(); titled {
				updates = append(updates, n)
			}
		}
	}
	return starts, updates
}

func endedDrafts(c *client, sid uuid.UUID) map[string][]string {
	out := map[string][]string{}
	for _, n := range c.notifications() {
		u := n.Update.ToolCallUpdate
		if string(n.SessionId) != sid.String() || u == nil {
			continue
		}
		if status, _ := u.Status.Value(); status == acp.ToolCallStatusFailed {
			wire, _ := json.Marshal(u)
			out[string(u.ToolCallId)] = append(out[string(u.ToolCallId)], string(wire))
		}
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

func toolForm(u acp.SessionUpdate) (string, bool) {
	if call := u.ToolCall; call != nil {
		name := ""
		if call.Name != nil {
			name = *call.Name
		}
		return fmt.Sprintf("tool_call %s %s %s %s %s %s", call.ToolCallId, call.Status, call.Title, name, call.Kind, call.RawInput), true
	}
	if update := u.ToolCallUpdate; update != nil {
		status, _ := update.Status.Value()
		raw, _ := update.RawInput.Value()
		return fmt.Sprintf("tool_call_update %s %s %s", update.ToolCallId, status, raw), true
	}
	return "", false
}

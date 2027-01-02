package gateway

import (
	"encoding/json"
	"net"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

const provenanceCall = "t1s1_toolu_provenance"

func provenanceSessions(t *testing.T, r *rig, addr net.Addr) (dispatch *client, root, child uuid.UUID) {
	t.Helper()
	dispatch = r.connectActor(addr, "dispatch-token")
	root = dispatch.newSession()
	child, err := r.log.Create(r.ctx, event.Service("dispatch"), sessionlog.SessionSpec{Parent: &root, Depth: 1, Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	return dispatch, root, child
}

func (r *rig) planCall(sid uuid.UUID, call string) { r.planTool(sid, call, "read") }

func (r *rig) planTool(sid uuid.UUID, call, tool string) {
	r.t.Helper()
	r.write(sid, mustEvent(r.t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: call, Name: tool, Args: json.RawMessage(`{"path":"notes.md"}`), Placement: event.PlacementDriver,
	}))
}

func (r *rig) startCall(sid uuid.UUID, call string) { r.startTool(sid, call, "read") }

func (r *rig) startTool(sid uuid.UUID, call, tool string) {
	r.t.Helper()
	r.planTool(sid, call, tool)
	r.write(sid, mustEvent(r.t, event.KindToolStarted, event.AuthorDriver, event.ToolStarted{CallID: call}))
}

func provenanceOf(c *client, sid uuid.UUID, call string) legionacp.ProvenanceResult {
	c.t.Helper()
	return actorExtension[legionacp.ProvenanceResult](c, legionacp.MethodProvenance, legionacp.ProvenanceParams{SessionID: sid.String(), ToolCallID: call})
}

// The owner of a session asks about a call whose start committed under the session's live lease:
// the answer names the session, its root, the call and the tool its plan names, says the start is
// in the log, open and live, and names no MCP server or MCP tool for a call that is not an MCP call.
// Two calls of one session name different tools, and the same call id names a third tool in the
// root, so each answer's tool is its own call's.
func TestProvenanceOfACommittedCall(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch, root, child := provenanceSessions(t, r, r.serveActors())
	const other = "t1s1_toolu_other"
	r.startTool(child, provenanceCall, "read")
	r.startTool(child, other, "glob")
	r.startTool(root, provenanceCall, "write")
	for _, c := range []struct {
		sid        uuid.UUID
		call, tool string
	}{{child, provenanceCall, "read"}, {child, other, "glob"}, {root, provenanceCall, "write"}} {
		got := provenanceOf(dispatch, c.sid, c.call)
		if got.ToolName != c.tool || got.Server != "" || got.MCPTool != "" {
			t.Fatalf("provenance of a committed call named tool %q on MCP server %q as %q, want tool %q and no MCP server",
				got.ToolName, got.Server, got.MCPTool, c.tool)
		}
		want := legionacp.ProvenanceResult{
			SessionID: c.sid.String(), RootSessionID: root.String(), ToolCallID: c.call, ToolName: c.tool,
			Started: true, Open: true, LiveEpoch: true,
		}
		if got != want {
			t.Fatalf("provenance of a committed call named %+v, want %+v", got, want)
		}
	}
}

// A call started under one lease is no current call once that lease is let go, or once another
// driver takes the session at a later epoch; a call started under the new lease is.
func TestProvenanceStaleEpoch(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch, _, child := provenanceSessions(t, r, r.serveActors())
	r.startCall(child, provenanceCall)
	first := r.epochs[child]
	if got := provenanceOf(dispatch, child, provenanceCall); !got.Started || !got.LiveEpoch {
		t.Fatalf("a call started under the live lease answered %+v, want started and a live epoch", got)
	}
	if err := r.log.Release(r.ctx, child, first); err != nil {
		t.Fatal(err)
	}
	if got := provenanceOf(dispatch, child, provenanceCall); !got.Started || got.LiveEpoch {
		t.Fatalf("a call whose lease was let go answered %+v, want started and no live epoch", got)
	}
	second, err := r.log.Acquire(r.ctx, child, "second-driver")
	if err != nil {
		t.Fatal(err)
	}
	if second <= first {
		t.Fatalf("the second lease has epoch %d, not after the first's %d", second, first)
	}
	if got := provenanceOf(dispatch, child, provenanceCall); !got.Started || got.LiveEpoch {
		t.Fatalf("a call started under an earlier lease answered %+v, want started and no live epoch", got)
	}
	r.mu.Lock()
	r.epochs[child] = second
	r.mu.Unlock()
	const later = "t2s1_toolu_later"
	r.startCall(child, later)
	if got := provenanceOf(dispatch, child, later); !got.Started || !got.LiveEpoch {
		t.Fatalf("a call started under the second lease answered %+v, want started and a live epoch", got)
	}
}

// A call whose tool_result committed is no current call, though its start and its lease are still
// the session's: the answer says it started under the live lease and is no longer open. Another call
// of the session that has no result yet stays open.
func TestProvenanceFinishedCall(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch, _, child := provenanceSessions(t, r, r.serveActors())
	const running = "t1s1_toolu_running"
	r.startCall(child, provenanceCall)
	r.startCall(child, running)
	r.write(child, mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{
		CallID: provenanceCall, Status: event.StatusOK, Result: event.TextResult("notes\n", false),
	}))
	if got := provenanceOf(dispatch, child, provenanceCall); !got.Started || !got.LiveEpoch || got.Open {
		t.Fatalf("a call whose tool_result committed answered %+v, want started, a live epoch and not open", got)
	}
	if got := provenanceOf(dispatch, child, running); !got.Started || !got.LiveEpoch || !got.Open {
		t.Fatalf("a started call with no tool_result answered %+v, want started, a live epoch and open", got)
	}
}

// A call of a session that ended is no current call, though the lease it started under has not
// run out: a driver commits the session's end before it lets its lease go.
func TestProvenanceEndedSession(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch, _, child := provenanceSessions(t, r, r.serveActors())
	r.startCall(child, provenanceCall)
	r.write(child, mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{
		CallID: provenanceCall, Status: event.StatusOK, Result: event.TextResult("notes\n", false),
	}))
	r.write(child, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	if got := provenanceOf(dispatch, child, provenanceCall); !got.Started || got.LiveEpoch {
		t.Fatalf("a call of a session that ended under its live lease answered %+v, want started and no live epoch", got)
	}
}

// A call the session holds no start for answers Started and Open false, not an error: one never
// planned, one planned but not started, and one started only in another session of the same root.
// An unknown session, an empty call id and a call id that holds a NUL are refused.
func TestProvenanceUnknownCall(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch, root, child := provenanceSessions(t, r, r.serveActors())
	const planned, elsewhere = "t1s1_toolu_planned", "t1s1_toolu_elsewhere"
	r.planCall(child, planned)
	r.startCall(root, elsewhere)
	for _, call := range []string{"t1s1_toolu_never", planned, elsewhere} {
		got := provenanceOf(dispatch, child, call)
		want := legionacp.ProvenanceResult{SessionID: child.String(), RootSessionID: root.String(), ToolCallID: call}
		if got != want {
			t.Fatalf("a call with no committed tool_started in the session answered %+v, want %+v", got, want)
		}
	}
	unknown := uuid.New()
	_, err := dispatch.conn.CallExtension(dispatch.ctx, legionacp.MethodProvenance, legionacp.ProvenanceParams{SessionID: unknown.String(), ToolCallID: provenanceCall})
	requireRefusal(t, err, codeResourceNotFound, legionacp.ErrSessionNotFound, unknown.String())
	for _, call := range []string{"", "t1s1_toolu_\x00"} {
		_, err = dispatch.conn.CallExtension(dispatch.ctx, legionacp.MethodProvenance, legionacp.ProvenanceParams{SessionID: child.String(), ToolCallID: call})
		requireRefusal(t, err, -32602, legionacp.ErrInvalidParams, "")
	}
}

// Provenance needs the Read right on the session. A person with no relation to it and a service
// that may only message it are refused, and the refusal names the session; the owner is answered.
func TestProvenanceNeedsRead(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	addr := r.listen([]access.Caller{
		{Actor: event.Person("alice@example.com"), Token: []byte("alice-token")},
		{Actor: event.Service("dispatch"), Token: []byte("dispatch-token")},
		{Actor: event.Service("relay"), Token: []byte("relay-token")},
	})
	dispatch, _, child := provenanceSessions(t, r, addr)
	r.startCall(child, provenanceCall)
	for _, token := range []string{"alice-token", "relay-token"} {
		other := r.connectActor(addr, token)
		raw, err := other.conn.CallExtension(other.ctx, legionacp.MethodProvenance, legionacp.ProvenanceParams{SessionID: child.String(), ToolCallID: provenanceCall})
		if err == nil {
			t.Fatalf("a caller without Read got provenance with %s: %s", token, raw)
		}
		requireRefusal(t, err, codeInvalidRequest, legionacp.ErrForbidden, child.String())
	}
	if got := provenanceOf(dispatch, child, provenanceCall); !got.Started {
		t.Fatalf("the owner's provenance answered %+v, want started", got)
	}
}

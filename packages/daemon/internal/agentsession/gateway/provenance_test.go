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

// provenanceSessions connects Dispatch as service:dispatch, lets it create a workspace-free root
// as it creates a run's session, and makes a child of that root, so the session a call names and
// its root differ. Dispatch owns both, as it owns the sessions it creates.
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

// planCall commits the plan of a driver-placed call, as a driver does before the call starts.
func (r *rig) planCall(sid uuid.UUID, call string) {
	r.t.Helper()
	r.write(sid, mustEvent(r.t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: call, Name: "read", Args: json.RawMessage(`{"path":"notes.md"}`), Placement: event.PlacementDriver,
	}))
}

// startCall commits the plan and the start of a driver-placed call under the rig's lease of sid.
func (r *rig) startCall(sid uuid.UUID, call string) {
	r.t.Helper()
	r.planCall(sid, call)
	r.write(sid, mustEvent(r.t, event.KindToolStarted, event.AuthorDriver, event.ToolStarted{CallID: call}))
}

func provenanceOf(c *client, sid uuid.UUID, call string) legionacp.ProvenanceResult {
	c.t.Helper()
	return actorExtension[legionacp.ProvenanceResult](c, legionacp.MethodProvenance, legionacp.ProvenanceParams{SessionID: sid.String(), ToolCallID: call})
}

// The owner of a session asks about a call whose start committed under the session's live lease:
// the answer names the session, its root and the call, says the start is in the log and live, and
// names no MCP server for a call that is not an MCP call.
func TestProvenanceOfACommittedCall(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch, root, child := provenanceSessions(t, r, r.serveActors())
	r.startCall(child, provenanceCall)
	r.startCall(root, provenanceCall)
	for _, sid := range []uuid.UUID{child, root} {
		got := provenanceOf(dispatch, sid, provenanceCall)
		want := legionacp.ProvenanceResult{SessionID: sid.String(), RootSessionID: root.String(), ToolCallID: provenanceCall, Started: true, LiveEpoch: true}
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

// A call the session holds no start for answers Started false, not an error: one never planned,
// one planned but not started, and one started only in another session of the same root. An
// unknown session and an empty call id are refused.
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
	_, err = dispatch.conn.CallExtension(dispatch.ctx, legionacp.MethodProvenance, legionacp.ProvenanceParams{SessionID: child.String()})
	requireRefusal(t, err, -32602, legionacp.ErrInvalidParams, "")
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

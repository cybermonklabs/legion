package gateway

import (
	"errors"
	"maps"
	"net"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (r *rig) serveAttemptCallers() net.Addr {
	r.t.Helper()
	return r.listen([]access.Caller{
		{Actor: event.Person("alice@example.com"), Token: []byte("alice-token")},
		{Actor: event.Service("dispatch"), Token: []byte("dispatch-token")},
		{Actor: event.Service("other"), Token: []byte("other-token")},
	})
}

// newRoot sends a workspace-free session/new under key, with extra in its _meta.
func newRoot(c *client, key string, extra map[string]any) (acp.NewSessionResponse, error) {
	c.t.Helper()
	meta := map[string]any{legionacp.KeyWorkspace: nil, legionacp.KeyDeliveryID: key}
	maps.Copy(meta, extra)
	return c.conn.NewSession(c.ctx, acp.NewSessionRequest{Cwd: "/", McpServers: []acp.McpServer{}, Meta: requestMeta(c.t, meta)})
}

// answeredAttempt is the creation attempt a session/new answer names, uuid.Nil for none.
func answeredAttempt(t *testing.T, resp acp.NewSessionResponse) uuid.UUID {
	t.Helper()
	if _, ok := resp.Meta[legionacp.KeyCreationAttempt]; !ok {
		return uuid.Nil
	}
	var attempt uuid.UUID
	if err := resp.Meta.Get(legionacp.KeyCreationAttempt, &attempt); err != nil || attempt == uuid.Nil {
		t.Fatalf("session/new answered creation attempt %s (%v), want a nonzero UUID", resp.Meta[legionacp.KeyCreationAttempt], err)
	}
	return attempt
}

// The first session/new under a key stores its creation attempt with the root, and answers it. A
// repeat under the same key with another attempt changes nothing: it answers the first session
// and the first attempt, as the lookup form does, and the log keeps the first. A root created with
// no attempt keeps none. Control creation-attempt-last-wins: the insert stores each repeat's
// attempt over the first, so a repeat answers its own.
func TestCreationAttemptEcho(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	dispatch := r.connectActor(r.serveAttemptCallers(), "dispatch-token")
	first, second := uuid.New(), uuid.New()

	created, err := newRoot(dispatch, "run:echo", map[string]any{legionacp.KeyCreationAttempt: first.String()})
	if err != nil {
		t.Fatal(err)
	}
	if got := answeredAttempt(t, created); got != first {
		t.Fatalf("session/new answered creation attempt %s, want its own, %s", got, first)
	}
	repeat, err := newRoot(dispatch, "run:echo", map[string]any{legionacp.KeyCreationAttempt: second.String()})
	if err != nil {
		t.Fatal(err)
	}
	if repeat.SessionId != created.SessionId {
		t.Fatalf("a repeat under the same key answered session %s, want the first, %s", repeat.SessionId, created.SessionId)
	}
	if got := answeredAttempt(t, repeat); got != first {
		t.Fatalf("a repeat answered creation attempt %s, want the first, %s", got, first)
	}
	found, err := newRoot(dispatch, "run:echo", map[string]any{legionacp.KeyLookupOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if found.SessionId != created.SessionId || answeredAttempt(t, found) != first {
		t.Fatalf("the lookup answered session %s with attempt %s, want %s with %s", found.SessionId, answeredAttempt(t, found), created.SessionId, first)
	}
	stored, err := r.log.RootByKey(r.ctx, attemptCaller, "run:echo")
	if err != nil || stored.ID.String() != string(created.SessionId) || stored.CreationAttempt != first {
		t.Fatalf("the log holds %+v (%v), want session %s with attempt %s", stored, err, created.SessionId, first)
	}

	plain, err := newRoot(dispatch, "run:plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := answeredAttempt(t, plain); got != uuid.Nil {
		t.Fatalf("a root created with no attempt answered attempt %s", got)
	}
	late, err := newRoot(dispatch, "run:plain", map[string]any{legionacp.KeyCreationAttempt: second.String()})
	if err != nil {
		t.Fatal(err)
	}
	if late.SessionId != plain.SessionId || answeredAttempt(t, late) != uuid.Nil {
		t.Fatalf("a repeat of a root created with no attempt answered session %s with attempt %s, want %s with none",
			late.SessionId, answeredAttempt(t, late), plain.SessionId)
	}

	for _, bad := range []any{uuid.Nil.String(), "not-a-uuid", 7} {
		_, err := newRoot(dispatch, "run:bad", map[string]any{legionacp.KeyCreationAttempt: bad})
		requireRefusal(t, err, -32602, legionacp.ErrInvalidParams, "")
	}
	_, err = dispatch.conn.NewSession(dispatch.ctx, acp.NewSessionRequest{Cwd: "/", McpServers: []acp.McpServer{}, Meta: requestMeta(t, map[string]any{
		legionacp.KeyWorkspace: nil, legionacp.KeyCreationAttempt: first.String(),
	})})
	requireRefusal(t, err, -32602, legionacp.ErrInvalidParams, "")
	if _, err := r.log.RootByKey(r.ctx, attemptCaller, "run:bad"); !errors.Is(err, sessionlog.ErrNoSession) {
		t.Fatalf("a refused creation attempt left a root: %v", err)
	}
}

// Only service:dispatch, acting for no one, may name a creation attempt. A person, another
// service and Dispatch acting for a person are refused, and nothing is created under their keys.
// Control creation-attempt-from-anyone: the gateway takes an attempt from any caller.
func TestCreationAttemptOnlyFromDispatch(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	addr := r.serveAttemptCallers()
	for _, tc := range []struct {
		name, token, actingFor string
		owner                  event.Actor
	}{
		{"person", "alice-token", "", event.Person("alice@example.com")},
		{"other_service", "other-token", "", event.Service("other")},
		{"dispatch_acting_for_a_person", "dispatch-token", aliceActor, event.Person("alice@example.com")},
	} {
		c := r.connectActor(addr, tc.token)
		extra := map[string]any{legionacp.KeyCreationAttempt: uuid.NewString()}
		if tc.actingFor != "" {
			extra[legionacp.KeyActingFor] = tc.actingFor
		}
		key := "run:" + tc.name
		resp, err := newRoot(c, key, extra)
		if err == nil {
			t.Fatalf("%s: %s set a creation attempt and session/new took it, answering %s", tc.name, tc.owner, resp.SessionId)
		}
		requireRefusal(t, err, -32600, legionacp.ErrForbidden, "")
		if root, err := r.log.RootByKey(r.ctx, tc.owner, key); !errors.Is(err, sessionlog.ErrNoSession) {
			t.Fatalf("%s: the refused session/new left root %+v (%v)", tc.name, root, err)
		}
		plain := map[string]any{}
		if tc.actingFor != "" {
			plain[legionacp.KeyActingFor] = tc.actingFor
		}
		if _, err := newRoot(c, key, plain); err != nil {
			t.Fatalf("%s: the same session/new without an attempt was refused: %v", tc.name, err)
		}
	}
}

// The lookup form of session/new answers the caller's own root under a key, and never creates
// one: an unknown key answers session_not_found, naming no session, and stays unknown; a root
// another caller made under the key is not the caller's. Control lookup-creates: the gateway
// ignores legionacp.KeyLookupOnly, so a lookup creates the root.
func TestLookupOnlyNeverCreates(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{}, nil)
	addr := r.serveAttemptCallers()
	dispatch := r.connectActor(addr, "dispatch-token")
	alice := r.connectActor(addr, "alice-token")
	lookup := map[string]any{legionacp.KeyLookupOnly: true}

	resp, err := newRoot(dispatch, "run:unknown", lookup)
	if err == nil {
		t.Fatalf("the lookup of an unknown key answered session %s; a lookup creates nothing", resp.SessionId)
	}
	requireRefusal(t, err, -32002, legionacp.ErrSessionNotFound, "")
	if root, err := r.log.RootByKey(r.ctx, attemptCaller, "run:unknown"); !errors.Is(err, sessionlog.ErrNoSession) {
		t.Fatalf("the lookup left root %+v (%v)", root, err)
	}

	attempt := uuid.New()
	created, err := newRoot(dispatch, "run:known", map[string]any{legionacp.KeyCreationAttempt: attempt.String()})
	if err != nil {
		t.Fatal(err)
	}
	found, err := newRoot(dispatch, "run:known", lookup)
	if err != nil || found.SessionId != created.SessionId || answeredAttempt(t, found) != attempt {
		t.Fatalf("the lookup answered session %s (%v), want %s with attempt %s", found.SessionId, err, created.SessionId, attempt)
	}
	_, err = newRoot(alice, "run:known", lookup)
	requireRefusal(t, err, -32002, legionacp.ErrSessionNotFound, "")
	_, err = dispatch.conn.NewSession(dispatch.ctx, acp.NewSessionRequest{Cwd: "/", McpServers: []acp.McpServer{}, Meta: requestMeta(t, lookup)})
	requireRefusal(t, err, -32602, legionacp.ErrInvalidParams, "")
}

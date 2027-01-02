package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func eventCount(t *testing.T, r *rig, sid uuid.UUID) int {
	t.Helper()
	evs, err := r.log.Range(r.ctx, sid, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// A service with no grant acts for no one: not the operator, the owner, the session itself or
// its ancestor. Every method refuses before anything commits, and the refusal names only what
// the request named.
func TestAnUngrantedServiceActsForNoOne(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", Executor: "local"}, sessionlog.Config{Operators: []string{"carol@example.com"}}, nil)
	addr := r.serveActors()
	alice := r.connectActor(addr, "alice-token")
	envoy := r.connectActor(addr, "envoy-token")
	root := alice.newSession()
	child, err := r.log.Create(r.ctx, event.SessionActor(root), sessionlog.SessionSpec{
		Parent: &root, Root: root, Key: "child", Agent: "default", Depth: 1,
		Workspace: &event.WorkspaceRef{ExecutorID: "local", Dir: "/work"},
	})
	if err != nil {
		t.Fatal(err)
	}
	before := map[uuid.UUID]int{root: eventCount(t, r, root), child: eventCount(t, r, child)}
	rootActor := "session:" + root.String()
	for _, tc := range []struct {
		name   string
		sid    uuid.UUID
		target string
	}{
		{"operator", root, carolActor},
		{"owner", root, aliceActor},
		{"itself", root, rootActor},
		{"ancestor", child, rootActor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.sid.String()
			relayed := requestMeta(t, map[string]any{legionacp.KeyActingFor: tc.target})
			want := fmt.Sprintf("%s may not set %s to %s: it holds no acts_for grant on the listener endpoint", envoyActor, legionacp.KeyActingFor, tc.target)
			forbidden := func(method string, err error) {
				t.Helper()
				code, data := errorData(t, err)
				if code != -32600 || data.Code != legionacp.ErrForbidden || data.SessionID != id || data.Detail != want {
					t.Errorf("%s acting for %s answered %d %+v; want forbidden on %s with detail %q", method, tc.target, code, data, id, want)
				}
			}
			_, err := envoy.conn.LoadSession(envoy.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(id), Cwd: "/work", McpServers: []acp.McpServer{}, Meta: relayed})
			forbidden("session/load", err)
			promptCtx, stop := context.WithTimeout(r.ctx, 5*time.Second)
			defer stop()
			_, err = envoy.conn.Prompt(promptCtx, acp.PromptRequest{SessionId: acp.SessionId(id), Prompt: []acp.ContentBlock{acp.TextBlock("relayed")}, Meta: relayed})
			forbidden("session/prompt", err)
			_, err = envoy.conn.CloseSession(envoy.ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(id), Meta: relayed})
			forbidden("session/close", err)
			quiet := false
			for _, req := range []struct {
				method string
				params any
			}{
				{legionacp.MethodHistory, legionacp.HistoryParams{SessionID: id, From: 1, To: 100, Meta: relayed}},
				{legionacp.MethodSubmit, legionacp.SubmitParams{SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock("relayed")}, Wake: &quiet, DeliveryID: "relayed-" + tc.name, Meta: relayed}},
				{legionacp.MethodCompact, legionacp.CompactParams{SessionID: id, Meta: relayed}},
				{legionacp.MethodClose, legionacp.CloseParams{SessionID: id, Meta: relayed}},
			} {
				_, err := envoy.conn.CallExtension(envoy.ctx, req.method, req.params)
				forbidden(req.method, err)
			}
			ownOnly := func(method string, err error) {
				t.Helper()
				code, data := errorData(t, err)
				if code != -32602 || !strings.Contains(data.Detail, legionacp.KeyActingFor) || strings.Contains(data.Detail, root.String()) || strings.Contains(data.Detail, child.String()) {
					t.Errorf("%s acting for %s answered %d %q; want -32602 naming %s and no session", method, tc.target, code, data.Detail, legionacp.KeyActingFor)
				}
			}
			_, err = envoy.conn.ListSessions(envoy.ctx, acp.ListSessionsRequest{Meta: relayed})
			ownOnly("session/list", err)
			_, err = envoy.conn.ResumeSession(envoy.ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(id), Cwd: "/work", McpServers: []acp.McpServer{}, Meta: relayed})
			ownOnly("session/resume", err)
		})
	}
	own, err := envoy.conn.ListSessions(envoy.ctx, acp.ListSessionsRequest{})
	if err != nil || len(own.Sessions) != 0 {
		t.Fatalf("the service's own session/list answered %+v, %v; want none of Alice's sessions", own.Sessions, err)
	}
	for sid, n := range before {
		if got := eventCount(t, r, sid); got != n {
			t.Fatalf("session %s has %d events after the refusals, want %d", sid, got, n)
		}
	}
}

// A grant covers the actors it names: a relay granted session:* may act for a session and not
// for a person.
func TestAGrantCoversOnlyTheActorsItNames(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", Executor: "local"}, sessionlog.Config{}, nil)
	addr := r.listen([]access.Caller{
		{Actor: event.Person("alice@example.com"), Token: []byte("alice-token")},
		{Actor: event.Service("relay"), Token: []byte("relay-token"), Grant: access.Grant{Endpoint: access.EndpointListener, Actors: []string{"session:*"}}},
	})
	alice := r.connectActor(addr, "alice-token")
	relay := r.connectActor(addr, "relay-token")
	sid := alice.newSession()
	id := sid.String()
	n := eventCount(t, r, sid)
	quiet := false
	submit := legionacp.SubmitParams{
		SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock("relayed")}, Wake: &quiet, DeliveryID: "as-alice",
		Meta: requestMeta(t, map[string]any{legionacp.KeyActingFor: aliceActor}),
	}
	_, err := relay.conn.CallExtension(relay.ctx, legionacp.MethodSubmit, submit)
	requireRefusal(t, err, -32600, legionacp.ErrForbidden, id)
	if _, data := errorData(t, err); !strings.Contains(data.Detail, "covers only session:*") {
		t.Fatalf("refusal detail %q, want the grant's patterns", data.Detail)
	}
	if got := eventCount(t, r, sid); got != n {
		t.Fatalf("session %s has %d events after the refusal, want %d", sid, got, n)
	}
	sessionActor := "session:" + id
	submit.DeliveryID = "as-session"
	submit.Meta = requestMeta(t, map[string]any{legionacp.KeyActingFor: sessionActor})
	committed := actorExtension[legionacp.SubmitResult](relay, legionacp.MethodSubmit, submit)
	got := actorExtension[legionacp.HistoryResult](alice, legionacp.MethodHistory, legionacp.HistoryParams{SessionID: id, From: committed.Seq, To: committed.Seq}).Events
	if len(got) != 1 || got[0].Actor != sessionActor || got[0].Via != "relay" {
		t.Fatalf("history = %+v, want the input as %s via relay", got, sessionActor)
	}
}

// The stdio endpoint takes no grant, so its actor acts as itself, even a service.
func TestStdioTakesNoActingFor(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", Executor: "local", StdioActor: event.Service("dispatch")}, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	id := sid.String()
	n := eventCount(t, r, sid)
	_, err := c.conn.CallExtension(c.ctx, legionacp.MethodClose, legionacp.CloseParams{SessionID: id, Meta: requestMeta(t, map[string]any{legionacp.KeyActingFor: aliceActor})})
	requireRefusal(t, err, -32600, legionacp.ErrForbidden, id)
	want := fmt.Sprintf("%s may not set %s to %s: the stdio endpoint takes no %s", dispatchActor, legionacp.KeyActingFor, aliceActor, legionacp.KeyActingFor)
	if _, data := errorData(t, err); data.Detail != want {
		t.Fatalf("refusal detail %q, want %q", data.Detail, want)
	}
	if got := eventCount(t, r, sid); got != n {
		t.Fatalf("session %s has %d events after the refusal, want %d", sid, got, n)
	}
	actorExtension[legionacp.Committed](c, legionacp.MethodClose, legionacp.CloseParams{SessionID: id})
}

// A grant holds on the endpoint it names and on no other.
func TestAGrantHoldsOnlyOnItsEndpoint(t *testing.T) {
	t.Parallel()
	alice := requestMeta(t, map[string]any{legionacp.KeyActingFor: aliceActor})
	dispatch := event.Service("dispatch")
	for _, tc := range []struct {
		endpoint access.Endpoint
		grant    access.Grant
		detail   string
	}{
		{access.EndpointStdio, dispatchGrant, "the stdio endpoint takes no " + legionacp.KeyActingFor},
		{access.EndpointListener, access.Grant{Endpoint: access.EndpointStdio, Actors: []string{"person:*"}}, "its acts_for grant is for the stdio endpoint, not the listener endpoint"},
	} {
		c := newConn(t.Context(), &Gateway{}, tc.endpoint, nil, dispatch)
		t.Cleanup(c.close)
		c.grant = tc.grant
		_, err := c.actorOf(alice)
		var relay relayRefused
		if !errors.As(err, &relay) || !strings.Contains(relay.detail, tc.detail) {
			t.Errorf("a grant for the %q endpoint used on the %s endpoint: got %v; want a refusal naming %q", tc.grant.Endpoint, tc.endpoint, err, tc.detail)
		}
	}
	c := newConn(t.Context(), &Gateway{}, access.EndpointListener, nil, dispatch)
	t.Cleanup(c.close)
	c.grant = dispatchGrant
	want := event.Person("alice@example.com")
	want.Via = dispatch.ID
	if got, err := c.actorOf(alice); err != nil || got != want {
		t.Fatalf("a listener grant on the listener: got %+v, %v; want %+v", got, err, want)
	}
}

// A listener refuses, before it accepts a connection, a grant its holder may not hold.
func TestServeRefusesGrantsItsCallersMayNotHold(t *testing.T) {
	t.Parallel()
	people := []string{"person:*"}
	for _, tt := range []struct {
		name   string
		caller access.Caller
		want   string
	}{
		{"person holder", access.Caller{Actor: event.Person("alice@example.com"), Token: []byte("alice-token"), Grant: access.Grant{Endpoint: access.EndpointListener, Actors: people}}, "only a service"},
		{"stdio grant", access.Caller{Actor: event.Service("dispatch"), Token: []byte("dispatch-token"), Grant: access.Grant{Endpoint: access.EndpointStdio, Actors: people}}, `"stdio" endpoint`},
		{"no endpoint", access.Caller{Actor: event.Service("dispatch"), Token: []byte("dispatch-token"), Grant: access.Grant{Actors: people}}, `"" endpoint`},
		{"service pattern", access.Caller{Actor: event.Service("dispatch"), Token: []byte("dispatch-token"), Grant: access.Grant{Endpoint: access.EndpointListener, Actors: []string{"service:*"}}}, `"service:*"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ln := &countingListener{}
			err := (&Gateway{}).Serve(t.Context(), ln, []access.Caller{tt.caller})
			if err == nil || !strings.Contains(err.Error(), tt.want) || ln.accepts != 0 {
				t.Fatalf("Serve returned %v after %d accepts, want %q and no accepts", err, ln.accepts, tt.want)
			}
		})
	}
	ln := &countingListener{}
	granted := access.Caller{Actor: event.Service("dispatch"), Token: []byte("dispatch-token"), Grant: dispatchGrant}
	if err := (&Gateway{}).Serve(t.Context(), ln, []access.Caller{granted}); ln.accepts != 1 {
		t.Fatalf("Serve with a listener grant returned %v after %d accepts, want it to accept", err, ln.accepts)
	}
}

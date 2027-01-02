package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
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

const (
	aliceActor    = "person:alice@example.com"
	bobActor      = "person:bob@example.com"
	carolActor    = "person:carol@example.com"
	dispatchActor = "service:dispatch"
)

func (r *rig) serveActors() net.Addr {
	r.t.Helper()
	return r.listen([]access.Caller{
		{Actor: event.Person("alice@example.com"), Token: []byte("alice-token")},
		{Actor: event.Person("bob@example.com"), Token: []byte("bob-token")},
		{Actor: event.Person("carol@example.com"), Token: []byte("carol-token")},
		{Actor: event.Service("dispatch"), Token: []byte("dispatch-token")},
	})
}

func (r *rig) connectActor(addr net.Addr, token string) *client {
	r.t.Helper()
	c := r.dial(addr)
	c.token = token
	c.initialize()
	return c
}

func requestMeta(t *testing.T, values map[string]any) acp.Meta {
	t.Helper()
	m, err := acp.NewMeta(values)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func requireRefusal(t *testing.T, err error, rpcCode int, code, sid string) {
	t.Helper()
	gotCode, data := errorData(t, err)
	if gotCode != rpcCode || data.Code != code || data.SessionID != sid {
		t.Fatalf("got JSON-RPC %d with %+v, want %d, %s, session %q", gotCode, data, rpcCode, code, sid)
	}
	if (code == "forbidden" || code == "delivery_id_taken") && data.Detail == "" {
		t.Fatalf("%s has no refusal detail", code)
	}
}

func actorExtension[T any](c *client, method string, params any) T {
	c.t.Helper()
	raw, err := c.conn.CallExtension(c.ctx, method, params)
	if err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
	var result T
	if err := json.Unmarshal(raw, &result); err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
	return result
}

func TestCallerActors(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{Operators: []string{"carol@example.com"}}, nil)
	addr := r.serveActors()
	alice := r.connectActor(addr, "alice-token")
	bob := r.connectActor(addr, "bob-token")
	carol := r.connectActor(addr, "carol-token")
	dispatch := r.connectActor(addr, "dispatch-token")
	create := acp.NewSessionRequest{Cwd: "/w/a", McpServers: []acp.McpServer{}, Meta: requestMeta(t, map[string]any{
		legionacp.KeyWorkspace:  legionacp.WorkspaceRef{ExecutorID: "E1", Dir: "/w/a"},
		legionacp.KeyDeliveryID: "root",
	})}
	created, err := alice.conn.NewSession(alice.ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	id := string(created.SessionId)
	sid := uuid.MustParse(id)
	state := legionacp.SessionParams{SessionID: id}
	if got := actorExtension[legionacp.StateResult](alice, legionacp.MethodState, state).Owner; got != aliceActor {
		t.Fatalf("owner = %q, want %s", got, aliceActor)
	}
	load := acp.LoadSessionRequest{SessionId: created.SessionId, Cwd: "/w/a", McpServers: []acp.McpServer{}}
	history := legionacp.HistoryParams{SessionID: id, From: 1, To: 100}
	compact := legionacp.CompactParams{SessionID: id}
	stopSession := legionacp.StopParams{SessionID: id}
	quiet := false
	submit := legionacp.SubmitParams{SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock("message")}, Wake: &quiet, DeliveryID: "message"}

	_, err = bob.conn.LoadSession(bob.ctx, load)
	requireRefusal(t, err, -32600, "forbidden", id)
	for _, req := range []struct {
		method string
		params any
	}{
		{legionacp.MethodHistory, history},
		{legionacp.MethodState, state},
		{legionacp.MethodSubmit, submit},
		{legionacp.MethodCompact, compact},
		{legionacp.MethodStop, stopSession},
		{legionacp.MethodSteering, legionacp.SteeringParams{SessionID: id, Prompt: submit.Prompt}},
		{legionacp.MethodWorkspace, legionacp.WorkspaceParams{SessionID: id, Reason: legionacp.WorkspaceRelease}},
	} {
		t.Run(req.method, func(t *testing.T) {
			_, err := bob.conn.CallExtension(bob.ctx, req.method, req.params)
			requireRefusal(t, err, -32600, "forbidden", id)
		})
	}
	_, err = bob.conn.CloseSession(bob.ctx, acp.CloseSessionRequest{SessionId: created.SessionId})
	requireRefusal(t, err, -32600, "forbidden", id)
	promptCtx, stopPrompt := context.WithTimeout(r.ctx, 5*time.Second)
	defer stopPrompt()
	pr := acp.PromptRequest{SessionId: created.SessionId, Prompt: submit.Prompt}
	_, err = bob.conn.Prompt(promptCtx, pr)
	requireRefusal(t, err, -32600, "forbidden", id)
	_, err = dispatch.conn.LoadSession(dispatch.ctx, load)
	requireRefusal(t, err, -32600, "forbidden", id)
	_, err = dispatch.conn.Prompt(promptCtx, pr)
	requireRefusal(t, err, -32600, "forbidden", id)

	cancel := acp.CancelNotification{SessionId: created.SessionId}
	if err := bob.conn.Cancel(bob.ctx, cancel); err != nil {
		t.Fatal(err)
	}
	_, err = bob.conn.CallExtension(bob.ctx, legionacp.MethodState, state)
	requireRefusal(t, err, -32600, "forbidden", id)
	if evs, err := r.log.Range(r.ctx, sid, 1, 100); err != nil || len(evs) != 0 {
		t.Fatalf("refused requests added events: %+v (%v)", evs, err)
	}
	warnings := 0
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, `"level":"WARN"`) && strings.Contains(line, bobActor) && strings.Contains(line, "forbidden") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("got %d cancel refusal warnings for %s: %s", warnings, bobActor, r.logs.String())
	}

	_, err = bob.conn.NewSession(bob.ctx, create)
	requireRefusal(t, err, -32600, "forbidden", "")
	create.Meta = requestMeta(t, map[string]any{legionacp.KeyDeliveryID: "root"})
	if newRoot, err := bob.conn.NewSession(bob.ctx, create); err != nil || newRoot.SessionId == "" || newRoot.SessionId == created.SessionId {
		t.Fatalf("Bob's root with Alice's delivery id = %v (%v), want a different session from %s", newRoot.SessionId, err, id)
	}

	committed := actorExtension[legionacp.SubmitResult](dispatch, legionacp.MethodSubmit, submit)
	got := actorExtension[legionacp.HistoryResult](alice, legionacp.MethodHistory, history).Events
	if len(got) != 1 || got[0].Seq != committed.Seq || got[0].Actor != dispatchActor || got[0].Via != "" {
		t.Fatalf("history = %+v, want Dispatch's input at %d", got, committed.Seq)
	}
	_, err = alice.conn.CallExtension(alice.ctx, legionacp.MethodSubmit, submit)
	requireRefusal(t, err, -32600, "delivery_id_taken", id)

	if _, err := carol.conn.LoadSession(carol.ctx, load); err != nil {
		t.Fatal(err)
	}
	actorExtension[legionacp.Committed](carol, legionacp.MethodCompact, compact)
	if err := carol.conn.Cancel(carol.ctx, cancel); err != nil {
		t.Fatal(err)
	}
	r.waitEvent(sid, event.KindCancelRequested, nil)
	actorExtension[legionacp.StopResult](carol, legionacp.MethodStop, stopSession)

	unknown := uuid.NewString()
	history.SessionID = unknown
	_, err = alice.conn.CallExtension(alice.ctx, legionacp.MethodHistory, history)
	requireRefusal(t, err, -32002, "session_not_found", unknown)

	c := r.dial(addr)
	init := c.initialize()
	var ext legionacp.ExtensionSet
	if err := init.AgentCapabilities.Meta.Get(legionacp.KeyExtensions, &ext); err != nil || len(ext.Requests) != 1 || ext.Requests[0] != legionacp.KeyActingFor {
		t.Fatalf("request extensions = %v (%v), want actingFor", ext.Requests, err)
	}
	requireRefusal(t, c.authenticate("unknown-token"), -32000, "auth_required", "")
	type attempt struct {
		actor string
		err   error
	}
	results := make(chan attempt, 2)
	for actor, token := range map[string]string{aliceActor: "alice-token", bobActor: "bob-token"} {
		go func() { results <- attempt{actor, c.authenticate(token)} }()
	}
	var winner string
	for range 2 {
		result := <-results
		if result.err != nil {
			requireRefusal(t, result.err, -32602, "invalid_params", "")
		} else if winner != "" {
			t.Fatal("two concurrent authentications succeeded on the same connection")
		} else {
			winner = result.actor
		}
	}
	if winner == "" {
		t.Fatal("neither valid token authenticated")
	}
	requireRefusal(t, c.authenticate("carol-token"), -32602, "invalid_params", "")
	root := c.newSession()
	if got := actorExtension[legionacp.StateResult](c, legionacp.MethodState, legionacp.SessionParams{SessionID: root.String()}).Owner; got != winner {
		t.Fatalf("authenticated as %q, created a session as %q", winner, got)
	}
}

func TestActingFor(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default"}, sessionlog.Config{Operators: []string{"carol@example.com"}}, nil)
	addr := r.serveActors()
	alice := r.connectActor(addr, "alice-token")
	bob := r.connectActor(addr, "bob-token")
	dispatch := r.connectActor(addr, "dispatch-token")
	sid := alice.newSession()
	carol := requestMeta(t, map[string]any{legionacp.KeyActingFor: carolActor})
	p := legionacp.StopParams{SessionID: sid.String(), Meta: carol}

	_, err := bob.conn.CallExtension(bob.ctx, legionacp.MethodStop, p)
	requireRefusal(t, err, -32600, "forbidden", sid.String())
	p.Meta = requestMeta(t, map[string]any{legionacp.KeyActingFor: bobActor})
	_, err = dispatch.conn.CallExtension(dispatch.ctx, legionacp.MethodStop, p)
	requireRefusal(t, err, -32600, "forbidden", sid.String())
	for _, value := range []any{"service:daemon", nil} {
		p.Meta = requestMeta(t, map[string]any{legionacp.KeyActingFor: value})
		_, err = dispatch.conn.CallExtension(dispatch.ctx, legionacp.MethodStop, p)
		rpcCode, data := errorData(t, err)
		if rpcCode != -32602 || data.Code != "invalid_params" {
			t.Fatalf("actingFor %v: got JSON-RPC %d with %+v, want invalid_params", value, rpcCode, data)
		}
	}
	p.Meta = carol
	firstStop := actorExtension[legionacp.StopResult](dispatch, legionacp.MethodStop, p)
	closeDone := make(chan error, 1)
	go func() {
		_, err := dispatch.conn.CloseSession(dispatch.ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(sid.String()), Meta: carol})
		closeDone <- err
	}()
	closeEvent := r.waitEvent(sid, event.KindStopRequested, func(ev event.Event) bool {
		stop, err := event.Decode[event.StopRequested](ev.Body)
		return err == nil && stop.Reason == acp.AgentMethodSessionClose
	})
	firstEvent := r.waitEvent(sid, event.KindStopRequested, func(ev event.Event) bool { return ev.Seq == firstStop.Seq })
	firstBody, err := event.Decode[event.StopRequested](firstEvent.Body)
	if err != nil {
		t.Fatal(err)
	}
	closeBody, err := event.Decode[event.StopRequested](closeEvent.Body)
	if err != nil {
		t.Fatal(err)
	}
	r.write(sid, mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: firstEvent.Seq, DeliveryID: firstBody.DeliveryID}))
	r.write(sid, mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: closeEvent.Seq, DeliveryID: closeBody.DeliveryID}))
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("session/close acting for Carol: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("session/close did not answer after completion")
	}
	got := actorExtension[legionacp.HistoryResult](dispatch, legionacp.MethodHistory, legionacp.HistoryParams{SessionID: sid.String(), From: 1, To: 100, Meta: carol}).Events
	var stops int
	for _, ev := range got {
		if ev.Kind != string(event.KindStopRequested) {
			continue
		}
		stops++
		if ev.Actor != carolActor || ev.Via != "dispatch" {
			t.Fatalf("stop event = %+v, want actor %s via dispatch", ev, carolActor)
		}
	}
	if stops != 2 {
		t.Fatalf("history = %+v, want exactly two authorized stop requests", got)
	}

	aliceMeta := requestMeta(t, map[string]any{legionacp.KeyActingFor: aliceActor})
	root, err := dispatch.conn.NewSession(dispatch.ctx, acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}, Meta: aliceMeta})
	if err != nil {
		t.Fatalf("session/new acting for Alice: %v", err)
	}
	relayed := r.connectActor(addr, "dispatch-token")
	if _, err := relayed.conn.LoadSession(relayed.ctx, acp.LoadSessionRequest{SessionId: root.SessionId, Cwd: "/work", McpServers: []acp.McpServer{}, Meta: aliceMeta}); err != nil {
		t.Fatalf("session/load acting for Alice: %v", err)
	}
	rootID := string(root.SessionId)
	if got := actorExtension[legionacp.StateResult](relayed, legionacp.MethodState, legionacp.SessionParams{SessionID: rootID, Meta: carol}).Owner; got != aliceActor {
		t.Fatalf("relayed session's owner = %s, want %s", got, aliceActor)
	}

	rootUUID := uuid.MustParse(rootID)
	promptMeta := requestMeta(t, map[string]any{legionacp.KeyActingFor: carolActor, legionacp.KeyDeliveryID: "relayed-prompt"})
	promptCtx, stopPrompt := context.WithTimeout(r.ctx, 10*time.Second)
	defer stopPrompt()
	done := make(chan error, 1)
	go func() {
		resp, err := relayed.conn.Prompt(promptCtx, acp.PromptRequest{SessionId: root.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("relayed prompt")}, Meta: promptMeta})
		if err == nil && resp.StopReason != acp.StopReasonCancelled {
			err = fmt.Errorf("stop reason = %v, want cancelled", resp.StopReason)
		}
		done <- err
	}()
	seq := r.waitInput(rootUUID, "relayed-prompt")
	r.startTurn(rootUUID, 1, seq)
	if err := relayed.conn.Cancel(relayed.ctx, acp.CancelNotification{SessionId: root.SessionId, Meta: carol}); err != nil {
		t.Fatal(err)
	}
	r.waitEvent(rootUUID, event.KindCancelRequested, nil)
	r.write(rootUUID, mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1}))
	r.endTurn(rootUUID, 1, event.CodeCancelled, seq)
	if err := <-done; err != nil {
		t.Fatalf("session/prompt acting for Carol: %v", err)
	}
	var relayedEvents []string
	for _, ev := range actorExtension[legionacp.HistoryResult](relayed, legionacp.MethodHistory, legionacp.HistoryParams{SessionID: rootID, From: 1, To: 100, Meta: carol}).Events {
		if ev.Kind == "input" || ev.Kind == "cancel_requested" {
			if ev.Actor != carolActor || ev.Via != "dispatch" {
				t.Fatalf("history event = %+v, want %s via dispatch", ev, carolActor)
			}
			relayedEvents = append(relayedEvents, ev.Kind)
		}
	}
	if !slices.Equal(relayedEvents, []string{"input", "cancel_requested"}) {
		t.Fatalf("relayed gateway events = %v, want input then cancel_requested", relayedEvents)
	}

	sessionActor := "session:" + rootID
	quiet := false
	submitted := actorExtension[legionacp.SubmitResult](relayed, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: rootID, Prompt: []acp.ContentBlock{acp.TextBlock("relayed from a session")}, Wake: &quiet,
		Meta: requestMeta(t, map[string]any{legionacp.KeyActingFor: sessionActor}),
	})
	fromSession := actorExtension[legionacp.HistoryResult](alice, legionacp.MethodHistory, legionacp.HistoryParams{SessionID: rootID, From: submitted.Seq, To: submitted.Seq}).Events
	if len(fromSession) != 1 || fromSession[0].Actor != sessionActor || fromSession[0].Via != "dispatch" {
		t.Fatalf("history = %+v, want the input as %s via dispatch", fromSession, sessionActor)
	}
}

func TestStdioActor(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", StdioActor: event.Person("alice@example.com")}, sessionlog.Config{}, nil)
	c := r.dialStdio()
	if got := c.initialize().AuthMethods; len(got) != 0 {
		t.Fatalf("stdio offered authentication: %+v", got)
	}
	sid := c.newSession()
	if got := actorExtension[legionacp.StateResult](c, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()}).Owner; got != aliceActor {
		t.Fatalf("owner = %q, want %s", got, aliceActor)
	}
	for _, tc := range []struct {
		actor  event.Actor
		detail string
	}{
		{event.Actor{}, "harness.stdio_actor"},
		{event.SessionActor(sid), "session:"},
	} {
		g := &Gateway{opts: Options{StdioActor: tc.actor}}
		var out bytes.Buffer
		err := g.ServeStdio(r.ctx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`+"\n"), &out)
		if err == nil || !strings.Contains(err.Error(), tc.detail) || out.Len() != 0 {
			t.Fatalf("ServeStdio with actor %+v: error %v, wrote %q, want an error naming %s before serving", tc.actor, err, out.String(), tc.detail)
		}
	}
}

type countingListener struct {
	net.Listener
	accepts int
}

func (ln *countingListener) Accept() (net.Conn, error) {
	ln.accepts++
	return nil, errors.New("listener was called")
}

func (ln *countingListener) Close() error { return nil }

func TestServeRefusesBadCallers(t *testing.T) {
	t.Parallel()
	alice, bob := event.Person("alice@example.com"), event.Person("bob@example.com")
	for _, tt := range []struct {
		name    string
		callers []access.Caller
		want    string
	}{
		{"no callers", nil, "caller"},
		{"empty token", []access.Caller{{Actor: alice}}, "empty token"},
		{"shared token", []access.Caller{{Actor: alice, Token: []byte("shared")}, {Actor: bob, Token: []byte("shared")}}, "token"},
		{"session actor", []access.Caller{{Actor: event.SessionActor(uuid.New()), Token: []byte("session-token")}}, "session:"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ln := &countingListener{}
			err := (&Gateway{}).Serve(t.Context(), ln, tt.callers)
			if err == nil || !strings.Contains(err.Error(), tt.want) || ln.accepts != 0 {
				t.Fatalf("Serve returned %v after %d accepts, want %q and no accepts", err, ln.accepts, tt.want)
			}
		})
	}
}

func TestReservedNamesRefusedAtEachEntry(t *testing.T) {
	t.Parallel()
	marker := event.Service("unrecorded")
	t.Run("callers", func(t *testing.T) {
		ln := &countingListener{}
		err := (&Gateway{}).Serve(t.Context(), ln, []access.Caller{{Actor: marker, Token: []byte("marker-token")}})
		if err == nil || !strings.Contains(err.Error(), marker.String()) || ln.accepts != 0 {
			t.Fatalf("callers accepted a reserved name: error %v, accepts %d", err, ln.accepts)
		}
	})
	t.Run("stdio_actor", func(t *testing.T) {
		g := &Gateway{opts: Options{StdioActor: marker, Logger: slog.New(slog.DiscardHandler)}}
		var out bytes.Buffer
		stream := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n")
		if err := g.ServeStdio(t.Context(), stream, &out); err == nil || !strings.Contains(err.Error(), marker.String()) || out.Len() != 0 {
			t.Fatalf("stdio_actor accepted a reserved name: error %v, wrote %q", err, out.String())
		}
	})
	t.Run("presented_identity", func(t *testing.T) {
		const token = "marker-token"
		c := newConn(t.Context(), &Gateway{}, []tokenCaller{{actor: marker, digest: sha256.Sum256([]byte(token))}}, event.Actor{})
		t.Cleanup(c.close)
		params := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken, Meta: requestMeta(t, map[string]any{legionacp.KeyToken: token})}
		_, err := c.Authenticate(t.Context(), params)
		if err == nil || c.actor != (event.Actor{}) {
			t.Fatalf("presented identity accepted a reserved name: actor %s, error %v", c.actor, err)
		}
	})
	t.Run("actingFor", func(t *testing.T) {
		r := newRig(t)
		service := r.connectActor(r.serveActors(), "dispatch-token")
		_, err := service.conn.CallExtension(service.ctx, legionacp.MethodStop, legionacp.StopParams{
			SessionID: uuid.NewString(),
			Meta:      requestMeta(t, map[string]any{legionacp.KeyActingFor: marker.String()}),
		})
		if err == nil {
			t.Fatal("actingFor accepted a reserved name")
		}
		rpcCode, data := errorData(t, err)
		if rpcCode != -32602 || data.Code != "invalid_params" || !strings.Contains(data.Detail, marker.String()) {
			t.Fatalf("actingFor accepted a reserved name at the gateway: JSON-RPC %d, %+v", rpcCode, data)
		}
	})
}

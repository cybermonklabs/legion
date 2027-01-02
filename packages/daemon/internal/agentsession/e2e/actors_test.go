package e2e

import (
	"encoding/json"
	"errors"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestActorsAcceptance(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		owner := r.dial()
		peer := r.dialAs("peer")
		operator := r.dialAs("operator")
		service := r.dialAs("service")
		sid := r.session(owner)
		id := sid.String()
		turn := owner.prompt(sid, "e2e-actors", "")
		started := r.waitEvent(sid, "the owner's tool to start", event.KindToolStarted, nil)
		call := decode[event.ToolStarted](t, started).CallID
		running := testwait.Until(t, "the owner's tool to have a running record", func() (toolwrap.Record, bool) {
			rec, ok := r.record(sid, call)
			return rec, ok && rec.State == toolwrap.StateRunning && rec.PGID > 0
		})

		const peerRead = "the peer must not read the owner's session"
		const peerWrite = "the peer must not change the owner's session"
		_, err := peer.conn.LoadSession(peer.ctx, acp.LoadSessionRequest{
			SessionId: acp.SessionId(id), Cwd: r.workDir, McpServers: []acp.McpServer{},
		})
		assertForbidden(t, id, peerRead, "session/load", err)
		history := legionacp.HistoryParams{SessionID: id, From: 1, To: legionacp.HistoryPage}
		_, err = peer.conn.CallExtension(peer.ctx, legionacp.MethodHistory, history)
		assertForbidden(t, id, peerRead, legionacp.MethodHistory, err)
		_, err = peer.conn.CallExtension(peer.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: id})
		assertForbidden(t, id, peerRead, legionacp.MethodState, err)
		_, err = peer.conn.Prompt(peer.ctx, acp.PromptRequest{
			SessionId: acp.SessionId(id), Prompt: []acp.ContentBlock{acp.TextBlock("peer prompt")},
		})
		assertForbidden(t, id, peerRead, "session/prompt", err)
		for _, req := range []struct {
			method string
			params any
		}{
			{legionacp.MethodSubmit, legionacp.SubmitParams{SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock("peer submit")}}},
			{legionacp.MethodClose, legionacp.CloseParams{SessionID: id, Reason: "peer close"}},
			{legionacp.MethodCompact, legionacp.CompactParams{SessionID: id}},
			{legionacp.MethodWorkspace, legionacp.WorkspaceParams{SessionID: id, Reason: legionacp.WorkspaceRelease}},
		} {
			_, err := peer.conn.CallExtension(peer.ctx, req.method, req.params)
			assertForbidden(t, id, peerWrite, req.method, err)
		}

		cancel := acp.CancelNotification{SessionId: acp.SessionId(id)}
		if err := peer.conn.Cancel(peer.ctx, cancel); err != nil {
			t.Fatalf("the peer's session/cancel notification: %v", err)
		}
		_, err = peer.conn.CallExtension(peer.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: id})
		assertForbidden(t, id, peerRead, legionacp.MethodState, err)
		if n := len(ofKind(r.events(sid), event.KindCancelRequested)); n != 0 {
			t.Fatalf("the peer's session/cancel committed %d cancel_requested events, want none", n)
		}
		stillRunning := false
		for _, rec := range r.records() {
			if rec.Session == sid && rec.Call == call && rec.PGID == running.PGID && rec.State == toolwrap.StateRunning {
				stillRunning = true
				break
			}
		}
		if !stillRunning {
			t.Fatal("the owner's tool must still be running after the peer's session/cancel is handled")
		}
		if err := syscall.Kill(-running.PGID, 0); err != nil {
			t.Fatalf("the running tool's process group %d is not live: %v", running.PGID, err)
		}

		wake := false
		submitted := actorCall[legionacp.SubmitResult](t, service, legionacp.MethodSubmit, legionacp.SubmitParams{
			SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock("quiet service input")}, Wake: &wake,
		})
		shown := actorCall[legionacp.HistoryResult](t, owner, legionacp.MethodHistory, history)
		input := historyAt(shown, submitted.Seq)
		if submitted.Seq <= 0 || submitted.Dup || input.Kind != "input" || input.Actor != "service:e2e-dispatch" || input.Via != "" {
			t.Fatalf("the service's submit answered %+v and history shows %+v, want a new input from service:e2e-dispatch", submitted, input)
		}
		if in, err := event.Decode[event.Input](input.Body); err != nil || in.Wake {
			t.Fatalf("the service's input is %+v (%v), want a quiet input", in, err)
		}
		closeFor := legionacp.CloseParams{SessionID: id, Reason: "end the actor acceptance session"}
		if err := closeFor.Meta.Set(legionacp.KeyActingFor, "person:e2e-peer@example.com"); err != nil {
			t.Fatal(err)
		}
		_, err = service.conn.CallExtension(service.ctx, legionacp.MethodClose, closeFor)
		assertForbidden(t, id, "the service acting for the peer must not close the owner's session", legionacp.MethodClose, err)

		if err := operator.conn.Cancel(operator.ctx, cancel); err != nil {
			t.Fatalf("the operator's session/cancel notification: %v", err)
		}
		if ended := turn.wait(t, 30*time.Second); ended.Turn != 1 || ended.Code != "cancelled" {
			t.Fatalf("the operator's session/cancel ended %+v, want turn 1 cancelled", ended)
		}
		testwait.Eventually(t, "the cancelled tool's process group to go", func() bool {
			return errors.Is(syscall.Kill(-running.PGID, 0), syscall.ESRCH)
		})

		const envoyRelay = "a service with no acts_for grant must not act for the operator"
		envoy := r.dialAs("envoy")
		var forOperator acp.Meta
		if err := forOperator.Set(legionacp.KeyActingFor, "person:e2e-operator@example.com"); err != nil {
			t.Fatal(err)
		}
		envoyClose := closeFor
		envoyClose.Meta = forOperator
		_, err = envoy.conn.CallExtension(envoy.ctx, legionacp.MethodClose, envoyClose)
		assertForbidden(t, id, envoyRelay, legionacp.MethodClose, err)
		_, err = envoy.conn.LoadSession(envoy.ctx, acp.LoadSessionRequest{
			SessionId: acp.SessionId(id), Cwd: r.workDir, McpServers: []acp.McpServer{}, Meta: forOperator,
		})
		assertForbidden(t, id, envoyRelay, "session/load", err)
		envoyHistory := history
		envoyHistory.Meta = forOperator
		_, err = envoy.conn.CallExtension(envoy.ctx, legionacp.MethodHistory, envoyHistory)
		assertForbidden(t, id, envoyRelay, legionacp.MethodHistory, err)
		if n := len(ofKind(r.events(sid), event.KindCloseRequested)); n != 0 {
			t.Fatalf("the refused relays committed %d close_requested events, want none", n)
		}

		if err := closeFor.Meta.Set(legionacp.KeyActingFor, "person:e2e-operator@example.com"); err != nil {
			t.Fatal(err)
		}
		closed := actorCall[legionacp.Committed](t, service, legionacp.MethodClose, closeFor)
		ended := r.waitEvent(sid, "the service acting for the operator to end the session", event.KindSessionEnded, nil)
		shown = actorCall[legionacp.HistoryResult](t, owner, legionacp.MethodHistory, history)
		request := historyAt(shown, closed.Seq)
		if closed.Dup || request.Kind != "close_requested" || request.Actor != "person:e2e-operator@example.com" || request.Via != "e2e-dispatch" {
			t.Fatalf("the service's close answered %+v and history shows %+v, want close_requested from person:e2e-operator@example.com via e2e-dispatch", closed, request)
		}
		end := historyAt(shown, ended.Seq)
		if end.Kind != "session_ended" || end.Seq <= request.Seq {
			t.Fatalf("history shows %+v after close_requested at %d, want a subsequent session_ended", end, request.Seq)
		}
		if body, err := event.Decode[event.SessionEnded](end.Body); err != nil || body.Code != "closed" {
			t.Fatalf("history shows session_ended %+v (%v), want code closed", body, err)
		}

		parent := r.session(owner)
		if ended := owner.prompt(parent, "e2e-tools", "").wait(t, time.Minute); ended.Code != "done" {
			t.Fatalf("the turn that starts a child ended %+v, want done", ended)
		}
		child := r.child(parent)
		task := r.waitEvent(child, "the parent's task in the child's log", event.KindInput, func(ev event.Event) bool {
			return decode[event.Input](t, ev).Source == event.SourceParent
		})
		if want := "session:" + parent.String(); task.Actor.String() != want || task.Actor.Via != "" {
			t.Errorf("the child's task has actor %+v, want %s directly", task.Actor, want)
		}
		childEnd := r.waitEvent(parent, "the child's end in the parent's log", event.KindInput, func(ev event.Event) bool {
			return decode[event.Input](t, ev).DeliveryID == event.ChildEndDeliveryID(child)
		})
		if want := "session:" + child.String(); childEnd.Actor.String() != want || childEnd.Actor.Via != "" {
			t.Errorf("the child-end input has actor %+v, want %s directly", childEnd.Actor, want)
		}
	})
}

func assertForbidden(t *testing.T, sid, what, method string, err error) {
	t.Helper()
	var refusal *acp.RequestError
	if !errors.As(err, &refusal) || refusal.Code != -32600 {
		t.Fatalf("%s: %s answered %v, want a forbidden refusal", what, method, err)
	}
	var data legionacp.ErrorData
	if err := json.Unmarshal(refusal.Data, &data); err != nil || data.Code != "forbidden" || data.SessionID != sid {
		t.Fatalf("%s: %s answered with data %s (%v), want code forbidden for session %s", what, method, refusal.Data, err, sid)
	}
}

func actorCall[T any](t *testing.T, c *client, method string, params any) T {
	t.Helper()
	raw, err := c.conn.CallExtension(c.ctx, method, params)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	var result T
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode %s response: %v", method, err)
	}
	return result
}

func historyAt(history legionacp.HistoryResult, seq int64) legionacp.HistoryEvent {
	for _, ev := range history.Events {
		if ev.Seq == seq {
			return ev
		}
	}
	return legionacp.HistoryEvent{}
}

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
			{legionacp.MethodStop, legionacp.StopParams{SessionID: id, Reason: "peer stop"}},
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
		stopFor := legionacp.StopParams{SessionID: id, Reason: "stop the actor acceptance session"}
		if err := stopFor.Meta.Set(legionacp.KeyActingFor, "person:e2e-peer@example.com"); err != nil {
			t.Fatal(err)
		}
		_, err = service.conn.CallExtension(service.ctx, legionacp.MethodStop, stopFor)
		assertForbidden(t, id, "the service acting for the peer must not stop the owner's session", legionacp.MethodStop, err)

		if err := operator.conn.Cancel(operator.ctx, cancel); err != nil {
			t.Fatalf("the operator's session/cancel notification: %v", err)
		}
		if ended := turn.wait(t, 30*time.Second); ended.Turn != 1 || ended.Code != "cancelled" {
			t.Fatalf("the operator's session/cancel ended %+v, want turn 1 cancelled", ended)
		}
		testwait.Eventually(t, "the cancelled tool's process group to go", func() bool {
			return errors.Is(syscall.Kill(-running.PGID, 0), syscall.ESRCH)
		})

		if err := stopFor.Meta.Set(legionacp.KeyActingFor, "person:e2e-operator@example.com"); err != nil {
			t.Fatal(err)
		}
		stopped := actorCall[legionacp.StopResult](t, service, legionacp.MethodStop, stopFor)
		complete := r.waitEvent(sid, "the operator's Stop to complete", event.KindStopComplete, func(ev event.Event) bool {
			return decode[event.StopComplete](t, ev).RequestSeq == stopped.Seq
		})
		shown = actorCall[legionacp.HistoryResult](t, owner, legionacp.MethodHistory, history)
		request := historyAt(shown, stopped.Seq)
		if stopped.Dup || request.Kind != "stop_requested" || request.Actor != "person:e2e-operator@example.com" || request.Via != "e2e-dispatch" {
			t.Fatalf("operator Stop returned %+v with history %+v", stopped, request)
		}
		end := historyAt(shown, complete.Seq)
		if end.Kind != "stop_complete" || end.Seq <= request.Seq {
			t.Fatalf("history shows %+v after Stop request %d", end, request.Seq)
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
		childResult := r.waitEvent(parent, "the child's result in the parent's log", event.KindInput, func(ev event.Event) bool {
			in := decode[event.Input](t, ev)
			return in.Source == event.SourceChildResult && in.SourceCall != "" && in.DeliveryID == event.ChildResultDeliveryID(child, in.SourceCall)
		})
		if want := "session:" + child.String(); childResult.Actor.String() != want || childResult.Actor.Via != "" {
			t.Errorf("the child result input has actor %+v, want %s directly", childResult.Actor, want)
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

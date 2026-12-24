package gateway

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestQuarantineAnswersPendingPromptAndNewClients(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "start work", "pending")
	seq := r.waitInput(sid, "pending")
	if p.answered() {
		t.Fatal("control: prompt returned before any turn or quarantine")
	}
	poison := mustEvent(t, event.KindInput, event.AuthorGateway, map[string]any{
		"delivery_id": "poison", "items": "invalid items",
	})
	poisonSeq, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner), poison, sessionlog.AppendOpts{})
	if err != nil || poisonSeq != seq+1 {
		t.Fatalf("append poison: seq=%d error=%v", poisonSeq, err)
	}
	const why = "event seq 2: invalid input items"
	for i := range 3 {
		epoch, err := r.log.Acquire(r.ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.log.RecordSessionFault(r.ctx, sid, epoch, poisonSeq, poisonSeq, true, why); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := r.log.Release(r.ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.waitUntil("the live set-aside explanation", func() bool { return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), why) })
	testwait.Eventually(t, "the pending prompt to return the set-aside error", p.answered)
	check := func(err error) {
		t.Helper()
		_, data := errorData(t, err)
		if data.Code != legionacp.ErrSessionQuarantined || data.Detail != why {
			t.Fatalf("quarantine: %+v, want code %q and reason %q", data, legionacp.ErrSessionQuarantined, why)
		}
	}
	check(p.err)
	fresh := r.dialStdio()
	fresh.initialize()
	loaded, err := fresh.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	var load legionacp.LoadResult
	if err := loaded.Meta.Get(legionacp.KeyLoad, &load); err != nil || load.ReplayStoppedAt != poisonSeq {
		t.Fatalf("partial replay did not locate the poison: %+v, %v", load, err)
	}
	fresh.waitUntil("the readable input before the poisoned event", func() bool {
		return strings.Contains(strings.Join(fresh.texts(sid, "user"), ""), "start work")
	})
	fresh.waitUntil("the quarantine reason on a fresh load", func() bool {
		return strings.Contains(strings.Join(fresh.texts(sid, "agent"), ""), why)
	})
	newPrompt := fresh.prompt(sid, "new work", "new")
	testwait.Eventually(t, "a new prompt to return without committing", newPrompt.answered)
	check(newPrompt.err)
	h, err := r.log.Head(r.ctx, sid)
	if err != nil || h.HeadSeq != poisonSeq || h.State != sessionlog.StateOpen {
		t.Fatalf("quarantine changed the transcript: head=%d state=%s error=%v", h.HeadSeq, h.State, err)
	}
	state := actorExtension[legionacp.StateResult](fresh, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
	if state.QuarantineReason != why {
		t.Fatalf("new client's state omits the reason: %+v", state)
	}
	submitted := actorExtension[legionacp.SubmitResult](fresh, legionacp.MethodSubmit,
		legionacp.SubmitParams{SessionID: sid.String(), DeliveryID: "queued", Prompt: []acp.ContentBlock{acp.TextBlock("queued")}})
	if submitted.Seq <= poisonSeq || submitted.QuarantineReason != why {
		t.Fatalf("async input wasn't acknowledged as queued: %+v", submitted)
	}
	if err := r.log.ClearQuarantine(r.ctx, sid, event.Person(testOwner), "repair completed"); err != nil {
		t.Fatal(err)
	}
	c.waitUntil("the live release notification", func() bool {
		return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "Session released")
	})
}

func TestQuarantineDoesNotOverwriteACommittedTurnEnd(t *testing.T) {
	t.Parallel()
	notices := make(chan sessionlog.Notice, 1)
	r := newRigWith(t, Options{StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(_ *rig, log Log) Log {
		return &stoppingLog{Log: log, notices: notices}
	})
	c := r.dialStdio()
	c.initialize()
	sid, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	p := c.prompt(sid, "start work", "pending")
	input := r.waitInput(sid, "pending")
	testwait.Eventually(t, "initial drain and prompt registration", func() bool {
		r.g.mu.Lock()
		defer r.g.mu.Unlock()
		for s := range r.g.streams[sid] {
			s.mu.Lock()
			waiting := len(s.waiters[input]) > 0 && s.next > input
			s.mu.Unlock()
			return waiting
		}
		return false
	})
	r.startTurn(sid, 1, input)
	ended := r.endTurn(sid, 1, event.CodeDone, input)
	if err := r.log.Release(r.ctx, sid, r.epochs[sid]); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		epoch, err := r.log.Acquire(r.ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.log.RecordSessionFault(r.ctx, sid, epoch, ended, ended, false, "the next replay failed"); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := r.log.Release(r.ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Only the state change arrives: the committed turn did not have its own kick.
	notices <- sessionlog.Notice{Session: sid, StateChanged: true}
	_, end := p.wait(t)
	if end.Turn != 1 || end.InputSeq != input {
		t.Fatalf("wrong completed turn: %+v", end)
	}
}

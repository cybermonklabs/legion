package gateway

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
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
	steering := legionacp.SteeringParams{SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock("steer")}}
	if err := steering.Meta.Set(legionacp.KeyDeliveryID, "steer"); err != nil {
		t.Fatal(err)
	}
	if steered := actorExtension[legionacp.SteeringResult](fresh, legionacp.MethodSteering, steering); steered.Outcome != legionacp.OutcomeQueued ||
		steered.QuarantineReason != why {
		t.Fatalf("a steer to a set-aside session answered %+v, want queued with the reason", steered)
	}
	compact := legionacp.CompactParams{SessionID: sid.String(), Method: "soft", DeliveryID: "queued-compaction"}
	queued := actorExtension[legionacp.Committed](fresh, legionacp.MethodCompact, compact)
	if queued.Seq <= submitted.Seq || queued.Dup || queued.QuarantineReason != why {
		t.Fatalf("quarantined compaction answered %+v; want a new queued request with the reason", queued)
	}
	repeat := actorExtension[legionacp.Committed](fresh, legionacp.MethodCompact, compact)
	if repeat.Seq != queued.Seq || !repeat.Dup || repeat.QuarantineReason != why {
		t.Fatalf("repeated quarantined compaction answered %+v; want the same queued request with the reason", repeat)
	}
	if err := r.log.ClearQuarantine(r.ctx, sid, event.Person(testOwner), "repair completed"); err != nil {
		t.Fatal(err)
	}
	c.waitUntil("the live release notification", func() bool {
		return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "Session released")
	})
}

func TestQuarantineAnswersPendingCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialTCP()
	c.initialize()
	sid := c.newSession()
	result := make(chan error, 1)
	go func() {
		_, err := c.conn.CallExtension(c.ctx, legionacp.MethodCompact,
			legionacp.CompactParams{SessionID: sid.String(), Method: "soft", DeliveryID: "pending-compaction"})
		result <- err
	}()
	req := r.waitEvent(sid, event.KindCompactRequested, nil)
	const why = "the driver could not compact this session"
	for i := range 3 {
		epoch, err := r.log.Acquire(r.ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.log.RecordSessionFault(r.ctx, sid, epoch, req.Seq, req.Seq, false, why); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := r.log.Release(r.ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	select {
	case err := <-result:
		_, data := errorData(t, err)
		if data.Code != legionacp.ErrSessionQuarantined || data.Detail != why {
			t.Fatalf("pending compaction answered %+v; want set-aside reason %q", data, why)
		}
	case <-r.ctx.Done():
		t.Fatal("pending compaction did not answer after the session was set aside")
	}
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
	notices <- sessionlog.Notice{Session: sid, StateChanged: true}
	_, end := p.wait(t)
	if end.Turn != 1 || end.InputSeq != input {
		t.Fatalf("wrong completed turn: %+v", end)
	}
}

type layoutLog struct {
	Log
	future    atomic.Int64
	panicking atomic.Bool
}

func (l *layoutLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	if l.panicking.Load() {
		panic("test: the panic value must not reach a client")
	}
	evs, err := l.Log.Range(ctx, sid, from, to)
	for i := range evs {
		if evs[i].Seq == l.future.Load() {
			evs[i].Version = 2
		}
	}
	return evs, err
}

func streamWithPendingPrompt(t *testing.T) (*rig, *layoutLog, *client, uuid.UUID, *prompt, int64) {
	t.Helper()
	var log *layoutLog
	r := newRigWith(t, Options{StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(_ *rig, inner Log) Log {
		log = &layoutLog{Log: inner}
		return log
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
	return r, log, c, sid, p, input
}

// A gateway that meets an event layout it cannot read tells the streaming client where the
// transcript stopped, refuses the waiting prompt with unsupported_event, and refuses the next
// prompt before storing it. Control: a stream that only logs the failure leaves the prompt
// waiting; a prompt that is stored first is kept although its client was refused.
func TestAnUnreadableEventStopsTheStreamAndSaysWhy(t *testing.T) {
	t.Parallel()
	r, log, c, sid, p, input := streamWithPendingPrompt(t)
	log.future.Store(input + 1)
	r.startTurn(sid, 1, input)
	c.waitUntil("the stopped-transcript notice", func() bool {
		return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "[Transcript stopped:")
	})
	testwait.Eventually(t, "the waiting prompt to be refused", p.answered)
	after := c.prompt(sid, "more work", "after")
	testwait.Eventually(t, "the next prompt to be refused", after.answered)
	for _, err := range []error{p.err, after.err} {
		if _, data := errorData(t, err); data.Code != legionacp.ErrUnsupportedEvent || !strings.Contains(data.Detail, "unsupported version 2") {
			t.Fatalf("refusal %+v, want %s naming the layout", data, legionacp.ErrUnsupportedEvent)
		}
	}
	if n := r.inputs(sid, "after"); n != 0 {
		t.Fatalf("a prompt refused for an unreadable stream was stored %d times", n)
	}
}

// A panic while a gateway shows a session stops only that session's stream: the client is told
// the transcript stopped and to reconnect, and the waiting prompt gets the same answer, without
// the panic's value. Control: a stream that stops silently leaves the client no notice.
func TestAStreamPanicTellsTheClient(t *testing.T) {
	t.Parallel()
	r, log, c, sid, p, input := streamWithPendingPrompt(t)
	log.panicking.Store(true)
	r.startTurn(sid, 1, input)
	c.waitUntil("the stopped-transcript notice", func() bool {
		return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "[Transcript stopped: this gateway failed")
	})
	testwait.Eventually(t, "the waiting prompt to be answered", p.answered)
	if _, data := errorData(t, p.err); data.Code != legionacp.ErrInternal || !strings.Contains(data.Detail, "reconnect") {
		t.Fatalf("refusal %+v, want an internal error that says to reconnect", data)
	}
	if strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "must not reach") {
		t.Fatal("the panic value reached the client")
	}
}

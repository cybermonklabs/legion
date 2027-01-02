package gateway

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestStopCompletionAnswersOnlySettledPrompts(t *testing.T) {
	t.Parallel()
	body, err := event.New(event.KindStopComplete, event.AuthorDriver, event.StopComplete{
		RequestSeq: 4, DeliveryID: "stop-1", SettledInputSeqs: []int64{2, 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	body.Seq = 7
	for _, seq := range []int64{2, 3} {
		got, ok := answers(body, seq)
		if !ok || got.stopped == nil || got.stopped.RequestSeq != 4 || got.seq != 7 {
			t.Fatalf("input %d: answer = %+v, %v; want stop completion at 7 for request 4", seq, got, ok)
		}
	}
	if _, ok := answers(body, 8); ok {
		t.Fatal("a stop completion answered an input it did not settle")
	}
}

func TestInputSettledAtDeliveryAnswersStopped(t *testing.T) {
	t.Parallel()
	input, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "input-1", Source: event.SourceACP, SettledBy: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	input.Seq = 6
	got, ok := answers(input, 6)
	if !ok || got.stopped == nil || got.stopped.RequestSeq != 4 {
		t.Fatalf("settled input answer = %+v, %v; want stopped by request 4", got, ok)
	}
	if _, ok := answers(input, 7); ok {
		t.Fatal("a settled input answered a different prompt")
	}
}

func TestStopStatusPreservesPendingDetails(t *testing.T) {
	t.Parallel()
	now := time.Unix(100, 0)
	child := uuid.MustParse("2aa92099-feb8-4b4e-a9e7-ce91311a39e5")
	inc := uuid.MustParse("647b9b7b-aadd-4b04-9bf1-bcd0d14d5142")
	status := sessionlog.StopStatus{
		Pending: []sessionlog.PendingStop{{Seq: 7, DeliveryID: "stop-1", Since: now.Add(-2 * time.Second)}},
		HeldBy:  []uuid.UUID{child}, OpenTurn: 3,
		OpenCalls:        []sessionlog.OpenCall{{CallID: "call-1", ExecutorID: "executor-1"}, {CallID: "call-2", ExecutorID: "executor-2"}},
		AwaitingEvidence: []sessionlog.EvidenceWait{{Incarnation: event.Incarnation{ExecutorID: "executor-1", Incarnation: inc}, HostRef: "pod:uid", Generation: 2, Lost: true, Evidence: "fence_only"}},
		Awaiting:         []uuid.UUID{child}, Quarantined: []uuid.UUID{child}, LegacyNamespaces: []string{"legacy-call"},
	}
	got := stopStatusWire(status, now)
	if got.OpenTurn != 3 || len(got.Stopping) != 1 || got.Stopping[0] != (legionacp.PendingStop{RequestSeq: 7, DeliveryID: "stop-1", PendingSeconds: 2}) {
		t.Fatalf("pending stop = %+v", got)
	}
	if len(got.WaitingFor.OpenCalls) != 2 || got.WaitingFor.OpenCalls[0].ExecutorID != "executor-1" || got.WaitingFor.OpenCalls[1].ExecutorID != "executor-2" {
		t.Fatalf("open calls = %+v", got.WaitingFor.OpenCalls)
	}
	if len(got.WaitingFor.AwaitingEvidence) != 1 || !got.WaitingFor.AwaitingEvidence[0].Lost || got.WaitingFor.AwaitingEvidence[0].Incarnation != inc.String() || got.WaitingFor.AwaitingEvidence[0].HostRef != "pod:uid" || got.WaitingFor.AwaitingEvidence[0].Evidence != "fence_only" {
		t.Fatalf("evidence = %+v", got.WaitingFor.AwaitingEvidence)
	}
	if len(got.HeldBy) != 1 || got.HeldBy[0] != child.String() || len(got.WaitingFor.Children) != 1 || got.WaitingFor.Children[0] != child.String() || len(got.WaitingFor.Quarantined) != 1 || got.WaitingFor.Quarantined[0] != child.String() || len(got.WaitingFor.LegacyNamespaces) != 1 || got.WaitingFor.LegacyNamespaces[0] != "legacy-call" {
		t.Fatalf("pending details = %+v", got)
	}
}

func TestCompactionBusyHasDistinctRefusal(t *testing.T) {
	t.Parallel()
	sid := uuid.New()
	code, data := errorData(t, logError(sid, sessionlog.ErrCompactionBusy))
	if code != codeInvalidRequest || data.Code != "compaction_busy" || data.SessionID != sid.String() {
		t.Fatalf("compaction refusal = %d, %+v; want compaction_busy for %s", code, data, sid)
	}
}

func TestStopReceiptAndCompletion(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	request := legionacp.StopParams{SessionID: sid.String(), DeliveryID: "stop-1"}
	call := func() legionacp.StopResult {
		t.Helper()
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodStop, request)
		if err != nil {
			t.Fatal(err)
		}
		var result legionacp.StopResult
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := call()
	if first.Seq <= 0 || first.Dup || first.CompleteSeq != 0 {
		t.Fatalf("initial stop = %+v", first)
	}
	repeat := call()
	if repeat.Seq != first.Seq || !repeat.Dup || repeat.CompleteSeq != 0 {
		t.Fatalf("repeated pending stop = %+v; first %+v", repeat, first)
	}
	complete := r.write(sid, mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: first.Seq, DeliveryID: request.DeliveryID}))[0]
	repeat = call()
	if repeat.Seq != first.Seq || !repeat.Dup || repeat.CompleteSeq != complete {
		t.Fatalf("completed retry = %+v; want request %d, completion %d", repeat, first.Seq, complete)
	}
}

func TestStopCompleteNotification(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodStop, legionacp.StopParams{SessionID: sid.String(), DeliveryID: "stop-1"})
	if err != nil {
		t.Fatal(err)
	}
	var receipt legionacp.StopResult
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	seq := r.write(sid, mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: receipt.Seq, DeliveryID: "stop-1"}))[0]
	c.waitUntil("the stop completion notification", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.stops) != 0
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	note := c.stops[0]
	if note.SessionID != sid.String() || note.RequestSeq != receipt.Seq || note.Seq != seq || note.DeliveryID != "stop-1" {
		t.Fatalf("stop notification = %+v", note)
	}
}

func TestPromptThenStopOnOneConnection(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	opts := Options{Agent: "default", Executor: "local", Version: "test", StdioActor: event.Person(testOwner)}
	opts.beforePromptHandler = func() { close(entered); <-release }
	r := newRigWith(t, opts, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "before stop", "prompt-before-stop")
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("prompt handler did not reach the hook")
	}
	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodStop, legionacp.StopParams{SessionID: sid.String(), DeliveryID: "stop-after-prompt"})
	if err != nil {
		t.Fatal(err)
	}
	var stop legionacp.StopResult
	if err := json.Unmarshal(raw, &stop); err != nil {
		t.Fatal(err)
	}
	once.Do(func() { close(release) })
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("a prompt received before the stop got no answer")
	}
	if p.err != nil || p.resp.StopReason != acp.StopReasonCancelled {
		t.Fatalf("prompt = %+v, %v; want cancelled", p.resp, p.err)
	}
	var stopped legionacp.StopComplete
	if err := p.resp.Meta.Get(legionacp.KeyStopped, &stopped); err != nil || stopped.RequestSeq != stop.Seq {
		t.Fatalf("stopped metadata = %+v, %v; want request %d", stopped, err, stop.Seq)
	}
	input := r.waitEvent(sid, event.KindInput, nil)
	body, err := event.Decode[event.Input](input.Body)
	if err != nil || body.ReceivedAfter == nil || *body.ReceivedAfter >= stop.Seq || body.SettledBy != stop.Seq || body.Wake {
		t.Fatalf("input = %+v, %v; want receipt before stop and settlement by %d", body, err, stop.Seq)
	}
}

func TestStopThenPromptOnOneConnection(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	opts := Options{Agent: "default", Executor: "local", Version: "test", StdioActor: event.Person(testOwner)}
	opts.beforeStopCommit = func() { close(entered); <-release }
	r := newRigWith(t, opts, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	type stopAnswer struct {
		raw json.RawMessage
		err error
	}
	stopped := make(chan stopAnswer, 1)
	go func() {
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodStop, legionacp.StopParams{SessionID: sid.String(), DeliveryID: "stop-before-prompt"})
		stopped <- stopAnswer{raw, err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("stop did not reach the commit hook")
	}
	p := c.prompt(sid, "after stop", "prompt-after-stop")
	once.Do(func() { close(release) })
	var answer stopAnswer
	select {
	case answer = <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop got no receipt")
	}
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	var stop legionacp.StopResult
	if err := json.Unmarshal(answer.raw, &stop); err != nil {
		t.Fatal(err)
	}
	r.write(sid, mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: stop.Seq, DeliveryID: "stop-before-prompt"}))
	input := r.waitEvent(sid, event.KindInput, nil)
	body, err := event.Decode[event.Input](input.Body)
	if err != nil || body.ReceivedAfter == nil || *body.ReceivedAfter < stop.Seq || body.SettledBy != 0 || !body.Wake {
		t.Fatalf("input = %+v, %v; want receipt at or after %d, wake and no settlement", body, err, stop.Seq)
	}
	r.startTurn(sid, 1, input.Seq)
	r.endTurn(sid, 1, event.CodeDone, input.Seq)
	if _, end := p.wait(t); end.Turn != 1 {
		t.Fatalf("prompt after stop ended in turn %d", end.Turn)
	}
}

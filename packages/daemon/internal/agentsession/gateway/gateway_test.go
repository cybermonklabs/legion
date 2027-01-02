package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// A prompt commits its input, streams the turn's reply, and answers when the turn that took the
// input ends, with the turn's code. A client that opted in gets the turn's end as a Legion
// notification and a stock client gets none; neither gets its own prompt back; every update of a
// committed event names its seq. A prompt with no delivery id gets one from its JSON-RPC id.
func TestPromptAnswersAtTheEndOfTheTurnThatTookIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	init := c.initialize()
	var ext legionacp.ExtensionSet
	var replay string
	var steering legionacp.SteeringSupported
	if err := init.AgentCapabilities.Meta.Get(legionacp.KeyExtensions, &ext); err != nil || !init.AgentCapabilities.LoadSession || !slices.Contains(ext.Prompt, legionacp.KeyDeliveryID) ||
		init.AgentCapabilities.Meta.Get(legionacp.KeyReplay, &replay) != nil || replay != legionacp.ReplayFromCheckpoint ||
		init.Meta.Get(legionacp.SteeringKey, &steering) != nil || !steering.Supported || len(init.AuthMethods) != 0 {
		t.Fatalf("initialize answered %+v, _meta %v, auth %v (extensions %+v, %v); want loadSession, the Legion extensions, replay from the checkpoint, steering and no authentication on stdio", init.AgentCapabilities, init.Meta, init.AuthMethods, ext, err)
	}
	sid := c.newSession()
	plain := r.dialTCP()
	plain.initializePlain()
	if _, err := plain.conn.LoadSession(plain.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}

	p := c.prompt(sid, "hello", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	r.reply(sid, 1, 1, "hi there")
	if p.answered() {
		t.Fatal("the prompt answered before its turn ended")
	}
	endSeq := r.endTurn(sid, 1, event.CodeDone, seq)

	resp, end := p.wait(t)
	if resp.StopReason != acp.StopReasonEndTurn || end.Code != "done" || end.Turn != 1 || end.Seq != endSeq || end.InputSeq != seq {
		t.Fatalf("prompt answered %s with %+v; want end_turn, turn 1 done at seq %d for input %d", resp.StopReason, end, endSeq, seq)
	}
	c.waitUntil("the reply and the turn's end", func() bool {
		return slices.Equal(c.texts(sid, "agent"), []string{"hi there"}) && len(c.turnEnds()) == 1
	})
	if got := c.texts(sid, "user"); len(got) != 0 {
		t.Fatalf("the client got its own prompt back: %q", got)
	}
	plain.waitUntil("the other client's prompt and the reply", func() bool {
		return slices.Equal(plain.texts(sid, "user"), []string{"hello"}) && slices.Equal(plain.texts(sid, "agent"), []string{"hi there"})
	})

	unnamed := plain.prompt(sid, "no id", "")
	in := r.waitEvent(sid, event.KindInput, func(ev event.Event) bool {
		body, err := event.Decode[event.Input](ev.Body)
		return err == nil && body.Items[0].Content[0].Text == "no id"
	})
	if body, _ := event.Decode[event.Input](in.Body); !strings.HasPrefix(body.DeliveryID, "acp:") || strings.Count(body.DeliveryID, ":") != 2 || !body.Wake || body.Source != event.SourceACP {
		t.Fatalf("a prompt with no Legion _meta committed %+v; want the delivery id acp:<connection>:<JSON-RPC id>, wake and source acp", body)
	}
	r.startTurn(sid, 2, in.Seq)
	r.endTurn(sid, 2, event.CodeDone, in.Seq)
	if _, end := unnamed.wait(t); end.Turn != 2 {
		t.Fatalf("the unnamed prompt answered turn %d, want 2", end.Turn)
	}
	if n := len(plain.turnEnds()); n != 0 {
		t.Fatalf("a client that did not opt in got %d Legion notifications", n)
	}
	for _, n := range plain.notifications() {
		var seq int64
		if err := n.Meta.Get(legionacp.KeySeq, &seq); err != nil || seq == 0 {
			t.Fatalf("the update %+v names no seq (%v)", n, err)
		}
	}
}

// The same delivery sent twice while its turn runs, from two connections, is one entry in the
// log, and both prompts answer at the end of the one turn that took it; sent again after that
// turn ended, it answers at once with the same end.
func TestARepeatedDeliveryIsOneInputAndBothPromptsAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, second := r.dialStdio(), r.dialTCP()
	first.initialize()
	second.initialize()
	sid := first.newSession()

	p1 := first.prompt(sid, "do it", "same")
	seq := r.waitInput(sid, "same")
	r.startTurn(sid, 1, seq)
	p2 := second.prompt(sid, "do it", "same")
	r.waitForPromptWaiters(sid, seq, 2)
	if n := r.inputs(sid, "same"); n != 1 {
		t.Fatalf("the log holds %d inputs of the delivery, want 1", n)
	}
	r.reply(sid, 1, 1, "done")
	r.endTurn(sid, 1, event.CodeDone, seq)

	_, end1 := p1.wait(t)
	_, end2 := p2.wait(t)
	if end1.Turn != 1 || end2.Turn != 1 || end1.InputSeq != seq || end2.InputSeq != seq {
		t.Fatalf("the prompts answered %+v and %+v; want both turn 1 for input %d", end1, end2, seq)
	}
	if n := r.inputs(sid, "same"); n != 1 {
		t.Fatalf("the log holds %d inputs of the delivery, want 1", n)
	}

	late := r.dialStdio()
	late.initialize()
	_, end3 := late.prompt(sid, "do it", "same").wait(t)
	if end3.Turn != 1 || end3.InputSeq != seq || r.inputs(sid, "same") != 1 {
		t.Fatalf("the delivery sent after its turn answered %+v with %d inputs logged; want turn 1 for input %d and one input", end3, r.inputs(sid, "same"), seq)
	}
}

// A prompt sent while a turn runs answers at the end of the turn that took it: the running one
// when it joined, the next one when the running turn ended without it.
func TestAPromptDuringATurnAnswersAtTheTurnThatTookIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()

	p1 := c.prompt(sid, "first", "d-1")
	s1 := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, s1)
	p2 := c.prompt(sid, "joins", "d-2")
	s2 := r.waitInput(sid, "d-2")
	r.endTurn(sid, 1, event.CodeDone, s1, s2)
	if _, end := p1.wait(t); end.Turn != 1 {
		t.Fatalf("the first prompt answered turn %d, want 1", end.Turn)
	}
	if _, end := p2.wait(t); end.Turn != 1 {
		t.Fatalf("the prompt that joined turn 1 answered turn %d", end.Turn)
	}

	p3 := c.prompt(sid, "second", "d-3")
	s3 := r.waitInput(sid, "d-3")
	r.startTurn(sid, 2, s3)
	p4 := c.prompt(sid, "too late", "d-4")
	s4 := r.waitInput(sid, "d-4")
	r.waitForPromptWaiters(sid, s4, 1)
	r.endTurn(sid, 2, event.CodeDone, s3)
	if _, end := p3.wait(t); end.Turn != 2 {
		t.Fatalf("the third prompt answered turn %d, want 2", end.Turn)
	}
	if p4.answered() {
		_, end := p4.wait(t)
		t.Fatalf("the prompt turn 2 did not take answered at turn %d", end.Turn)
	}
	r.startTurn(sid, 3, s4)
	r.endTurn(sid, 3, event.CodeDone, s4)
	if _, end := p4.wait(t); end.Turn != 3 {
		t.Fatalf("the fourth prompt answered turn %d, want 3", end.Turn)
	}
}

// session/cancel appends a cancel request, and the prompt answers cancelled when the driver ends
// the turn so, rather than failing when the SDK cancels the request.
func TestCancelEndsThePromptCancelled(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()

	p := c.prompt(sid, "long job", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	if err := c.conn.Cancel(c.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())}); err != nil {
		t.Fatal(err)
	}
	r.waitEvent(sid, event.KindCancelRequested, nil)
	r.write(sid, mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1}))
	r.endTurn(sid, 1, event.CodeCancelled, seq)
	resp, end := p.wait(t)
	if resp.StopReason != acp.StopReasonCancelled || end.Code != "cancelled" {
		t.Fatalf("the cancelled prompt answered %s (%+v), want cancelled", resp.StopReason, end)
	}
}

// session/load replays from the newest checkpoint: its window items, then the events after it,
// never what the checkpoint covers; with afterSeq it replays only the events after that seq.
func TestLoadReplaysFromTheNewestCheckpoint(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	writer := r.dialStdio()
	writer.initialize()
	sid := writer.newSession()

	old := writer.prompt(sid, "old question", "d-1")
	s1 := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, s1)
	r.reply(sid, 1, 1, "old answer")
	covers := r.endTurn(sid, 1, event.CodeDone, s1)
	old.wait(t)
	r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: covers,
		WindowItems: []event.Item{event.Text(event.RoleUser, "summary of the old exchange")},
	}))
	recent := writer.prompt(sid, "new question", "d-2")
	s2 := r.waitInput(sid, "d-2")
	r.startTurn(sid, 2, s2)
	r.reply(sid, 2, 1, "new answer")
	head := r.endTurn(sid, 2, event.CodeDone, s2)
	recent.wait(t)

	reader := r.dialTCP()
	reader.initialize()
	resp, err := reader.conn.LoadSession(reader.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	var result legionacp.LoadResult
	if err := resp.Meta.Get(legionacp.KeyLoad, &result); err != nil || !result.FromCheckpoint || result.HeadSeq != head {
		t.Fatalf("load answered %+v (%v); want it from the checkpoint to seq %d", result, err, head)
	}
	if got, want := reader.texts(sid, "user"), []string{"summary of the old exchange", "new question"}; !slices.Equal(got, want) {
		t.Fatalf("the replay showed the user %q, want %q", got, want)
	}
	if got, want := reader.texts(sid, "agent"), []string{"new answer"}; !slices.Equal(got, want) {
		t.Fatalf("the replay showed the agent %q, want %q", got, want)
	}
	if n := len(reader.turnEnds()); n != 0 {
		t.Fatalf("the replay notified %d turn ends again", n)
	}

	again := r.dialStdio()
	again.initialize()
	req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyAfterSeq, covers); err != nil {
		t.Fatal(err)
	}
	resp, err = again.conn.LoadSession(again.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Meta.Get(legionacp.KeyLoad, &result); err != nil || result.FromCheckpoint || result.HeadSeq != head {
		t.Fatalf("a load after seq %d answered %+v (%v); want it without the checkpoint, to seq %d", covers, result, err, head)
	}
	if got, want := again.texts(sid, "user"), []string{"new question"}; !slices.Equal(got, want) {
		t.Fatalf("a load after seq %d showed the user %q, want %q", covers, got, want)
	}
	if got, want := again.texts(sid, "agent"), []string{"new answer"}; !slices.Equal(got, want) {
		t.Fatalf("a load after seq %d showed the agent %q, want %q", covers, got, want)
	}
}

func TestAnUncheckablePromptDoesNotCommit(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{
		Agent: "default", StdioActor: event.Person(testOwner),
		Agents: func(string) ([]byte, string, error) {
			return []byte("---\nname: default\nmodel: mock/window\nskills: [missing-at-gateway]\n---\nAnswer.\n"), "", nil
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{
			"mock": {Models: map[string]agentdef.ModelEntry{"window": {ContextWindow: 4000}}},
		}},
	}, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	_, err := c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: sid.String(), DeliveryID: "missing-skill", Prompt: []acp.ContentBlock{acp.TextBlock("An ordinary prompt.")},
	})
	if code, data := errorData(t, err); code != -32603 || !strings.Contains(data.Detail, "missing-at-gateway") {
		t.Fatalf("uncheckable prompt got %v; want the skill lookup error", err)
	}
	if evs, err := r.log.Range(c.ctx, sid, 1, 10); err != nil || len(evs) != 0 {
		t.Fatalf("uncheckable prompt committed events: %v, %v", evs, err)
	}
	_, err = c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: sid.String(), DeliveryID: "oversized-with-missing-skill",
		Prompt: []acp.ContentBlock{acp.TextBlock(strings.Repeat("text", 4001))},
	})
	if code, data := errorData(t, err); code != -32602 || data.Code != legionacp.ErrPromptTooLarge {
		t.Fatalf("the oversized prompt answered %v despite exceeding the window without any skills", err)
	}
}

// The submit method answers once the input is committed, with the seq the log gave it, the first
// seq for a repeat, and the turn running when it committed; _session/steering commits the same
// way, or nothing when no turn runs and the client asked to send a prompt itself. A quiet input
// goes only through submit: a prompt always wakes.
func TestSubmitAnswersWithTheCommittedSeq(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialTCP()
	c.initialize()
	sid := c.newSession()

	submit := func(deliveryID string) legionacp.SubmitResult {
		t.Helper()
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{SessionID: sid.String(), DeliveryID: deliveryID, Prompt: []acp.ContentBlock{acp.TextBlock("note")}})
		if err != nil {
			t.Fatal(err)
		}
		var res legionacp.SubmitResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := submit("s-1")
	if first.Dup || first.JoinedTurn != 0 || first.Seq != r.waitInput(sid, "s-1") {
		t.Fatalf("submit answered %+v; want the committed seq, no repeat and no running turn", first)
	}
	if again := submit("s-1"); !again.Dup || again.Seq != first.Seq {
		t.Fatalf("the repeat answered %+v; want dup and seq %d", again, first.Seq)
	}
	r.startTurn(sid, 1, first.Seq)
	if during := submit("s-2"); during.Dup || during.JoinedTurn != 1 {
		t.Fatalf("a submit during turn 1 answered %+v; want joined turn 1", during)
	}

	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
	if err != nil {
		t.Fatal(err)
	}
	var state legionacp.StateResult
	if err := json.Unmarshal(raw, &state); err != nil || state.OpenTurn != 1 || state.Agent != "default" {
		t.Fatalf("state answered %+v (%v); want turn 1 open on the default agent", state, err)
	}
	raw, err = c.conn.CallExtension(c.ctx, legionacp.MethodHistory, legionacp.HistoryParams{SessionID: sid.String(), From: 1, To: 100})
	if err != nil {
		t.Fatal(err)
	}
	var history legionacp.HistoryResult
	if err := json.Unmarshal(raw, &history); err != nil || len(history.Events) != 3 || history.Events[1].Kind != "turn_started" {
		t.Fatalf("history answered %+v (%v); want the input, the turn's start and the second input", history, err)
	}

	steer := func(sid string, promptRequired bool) legionacp.SteeringResult {
		t.Helper()
		p := legionacp.SteeringParams{SessionID: sid, Prompt: []acp.ContentBlock{acp.TextBlock("steer")}}
		if promptRequired {
			if err := p.Meta.Set(legionacp.SteeringKey, legionacp.SteeringMeta{IdleBehavior: legionacp.IdlePromptRequired}); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodSteering, p)
		if err != nil {
			t.Fatal(err)
		}
		var res legionacp.SteeringResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := steer(sid.String(), true); res.Outcome != legionacp.OutcomeInjected {
		t.Fatalf("steering during turn 1 answered %+v, want injected", res)
	}
	idle := c.newSession()
	if res := steer(idle.String(), true); res.Outcome != legionacp.OutcomePromptRequired || res.Reason != legionacp.ReasonNoRunningTurn {
		t.Fatalf("steering an idle session that asked for a prompt answered %+v, want promptRequired", res)
	}
	if evs, err := r.log.Range(r.ctx, idle, 1, 100); err != nil || len(evs) != 0 {
		t.Fatalf("a promptRequired steer committed %d events (%v), want none", len(evs), err)
	}
	if res := steer(idle.String(), false); res.Outcome != legionacp.OutcomeStartedNewTurn {
		t.Fatalf("steering an idle session answered %+v, want startedNewTurn", res)
	}
	if in, err := event.Decode[event.Input](r.waitEvent(idle, event.KindInput, nil).Body); err != nil || !in.Wake {
		t.Fatalf("the steer committed %+v (%v), want a wake input", in, err)
	}

	quiet := c.newSession()
	wake := false
	if _, err := c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{SessionID: quiet.String(), DeliveryID: "q-1", Wake: &wake, Prompt: []acp.ContentBlock{acp.TextBlock("fyi")}}); err != nil {
		t.Fatal(err)
	}
	if in, err := event.Decode[event.Input](r.waitEvent(quiet, event.KindInput, nil).Body); err != nil || in.Wake {
		t.Fatalf("the quiet submit committed %+v (%v), want an input that does not wake", in, err)
	}
	req := acp.PromptRequest{SessionId: acp.SessionId(quiet.String()), Prompt: []acp.ContentBlock{acp.TextBlock("quiet prompt")}}
	if err := errors.Join(req.Meta.Set(legionacp.KeyDeliveryID, "q-2"), req.Meta.Set(legionacp.KeyWake, false)); err != nil {
		t.Fatal(err)
	}
	var refusal *acp.RequestError
	if _, err := c.conn.Prompt(c.ctx, req); !errors.As(err, &refusal) || refusal.Code != -32602 || r.inputs(quiet, "q-2") != 0 {
		t.Fatalf("a prompt that does not wake answered %v with %d inputs committed; want it refused and nothing committed", err, r.inputs(quiet, "q-2"))
	}
}

// A prompt waiting when its session ends answers session_ended, naming the session's state, and an
// ended session takes no further prompt or submit.
func TestAnEndedSessionTakesNoInput(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()

	p := c.prompt(sid, "last words", "d-1")
	r.waitInput(sid, "d-1")
	r.write(sid, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	ended := func(what string, err error) {
		t.Helper()
		if _, data := errorData(t, err); data.Code != legionacp.ErrSessionEnded || data.State != "ended" || data.SessionID != sid.String() {
			t.Fatalf("%s answered %v; want %s naming the session and the state ended", what, err, legionacp.ErrSessionEnded)
		}
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt waiting on an ended session got no answer")
	}
	ended("the prompt waiting when the session ended", p.err)
	bounded, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	_, err := c.conn.Prompt(bounded, acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock("too late")}})
	ended("a prompt on the ended session", err)
	_, err = c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{SessionID: sid.String(), DeliveryID: "s-1", Prompt: []acp.ContentBlock{acp.TextBlock("too late")}})
	ended("a submit on the ended session", err)
	if n := r.inputs(sid, "s-1"); n != 0 {
		t.Fatalf("the ended session's log took %d inputs of the refused submit", n)
	}
}

// A prompt whose session ends between the moment the gateway takes it and the moment its input
// would commit answers session_ended, not waiting for a turn that never comes.
func TestAPromptRacingTheSessionsEndAnswersSessionEnded(t *testing.T) {
	t.Parallel()
	var once sync.Once
	r := newRigWith(t, Options{Agent: "default", Version: "test", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(r *rig, log Log) Log {
		return hookedLog{Log: log, before: func(sid uuid.UUID) {
			once.Do(func() {
				r.write(sid, mustEvent(r.t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
			})
		}}
	})
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	bounded, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	_, err := c.conn.Prompt(bounded, acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock("racing the end")}})
	if _, data := errorData(t, err); data.Code != legionacp.ErrSessionEnded {
		t.Fatalf("the prompt racing the session's end answered %v; want %s", err, legionacp.ErrSessionEnded)
	}
}

// A prompt, a submit and a state read of a session the harness does not hold answer
// session_not_found.
func TestAnUnknownSessionAnswersSessionNotFound(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	unknown := uuid.New()
	_, err := c.conn.Prompt(c.ctx, acp.PromptRequest{SessionId: acp.SessionId(unknown.String()), Prompt: []acp.ContentBlock{acp.TextBlock("anyone?")}})
	if code, data := errorData(t, err); code != codeResourceNotFound || data.Code != legionacp.ErrSessionNotFound || data.SessionID != unknown.String() {
		t.Fatalf("a prompt to an unknown session answered %v; want %d %s naming it", err, codeResourceNotFound, legionacp.ErrSessionNotFound)
	}
	for _, method := range []string{legionacp.MethodSubmit, legionacp.MethodState} {
		_, err := c.conn.CallExtension(c.ctx, method, legionacp.SubmitParams{SessionID: unknown.String(), Prompt: []acp.ContentBlock{acp.TextBlock("anyone?")}})
		if _, data := errorData(t, err); data.Code != legionacp.ErrSessionNotFound {
			t.Fatalf("%s of an unknown session answered %v; want %s", method, err, legionacp.ErrSessionNotFound)
		}
	}
}

func TestHistoryRecoveryNoticesReachConnectedClients(t *testing.T) {
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	first := c.prompt(sid, "first", "history-refusal")
	seq := r.waitInput(sid, "history-refusal")
	r.startTurn(sid, 1, seq)
	refused := r.write(sid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, RequestSeq: seq, Items: []event.Item{}, Fault: &event.Fault{Status: 400, HistoryRefusal: event.HistoryRefusedPlain},
	}))[0]
	r.endTurn(sid, 1, event.CodeHistoryRefused, seq)
	_, end := first.wait(t)
	if end.Code != string(event.CodeHistoryRefused) {
		t.Fatalf("first prompt ended %q", end.Code)
	}
	second := c.prompt(sid, "continue", "history-repair")
	next := r.waitInput(sid, "history-repair")
	r.startTurn(sid, 2, next)
	r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: seq, HistoryRefusalSeq: refused,
		WindowItems: []event.Item{event.Text(event.RoleUser, event.HistoryRecoveryNotice)},
	}))
	r.reply(sid, 2, 1, "resumed")
	r.endTurn(sid, 2, event.CodeDone, next)
	second.wait(t)
	got := strings.Join(c.texts(sid, "agent"), "\n")
	if !strings.Contains(got, "This turn stopped") || !strings.Contains(got, event.HistoryRecoveryNotice) ||
		strings.Index(got, event.HistoryRecoveryNotice) >= strings.Index(got, "resumed") {
		t.Fatalf("live client got %q; want refusal and compaction notices before the next answer", got)
	}
	third := c.prompt(sid, "again", "history-repair-fails")
	again := r.waitInput(sid, "history-repair-fails")
	r.startTurn(sid, 3, again)
	r.write(sid, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{
		Order: []event.Method{event.MethodShake}, Attempts: []event.Attempt{}, Reason: "no method of the order produced a checkpoint",
		HistoryRefusalSeq: refused,
	}))
	r.endTurn(sid, 3, event.CodeHistoryRefused, again)
	resp, end := third.wait(t)
	if end.Code != string(event.CodeHistoryRefused) || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("the failed repair's prompt ended %q with stop reason %q; want history_refused and end_turn", end.Code, resp.StopReason)
	}
	if got := strings.Join(c.texts(sid, "agent"), "\n"); !strings.Contains(got, "could not repair the refused context") {
		t.Fatalf("live client got %q; want the failed repair notice", got)
	}
}

func TestEveryTurnCodeHasAStopReason(t *testing.T) {
	t.Parallel()
	codes := event.TurnCodes()
	if len(codes) == 0 {
		t.Fatal("event.TurnCodes lists no turn code")
	}
	for _, code := range codes {
		if _, ok := legionacp.StopReason(string(code)); !ok {
			t.Errorf("turn code %q has no stop reason in legionacp's table", code)
		}
	}
	for _, code := range legionacp.StopReasonCodes() {
		if !slices.Contains(codes, event.TurnCode(code)) {
			t.Errorf("legionacp's table holds %q, which event.TurnCodes does not list", code)
		}
	}
}

// A session/cancel sent right after a session/prompt cancels the turn the prompt starts: its
// cancel request commits after the prompt's input, however long the input takes to commit.
func TestACancelRightAfterAPromptCommitsAfterItsInput(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sid, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	log := &outsideBubbleLog{inner: r.log, ctx: r.ctx, calls: make(chan func()), done: make(chan struct{})}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		for fn := range log.calls {
			fn()
			log.done <- struct{}{}
		}
	}()
	defer func() {
		close(log.calls)
		<-workerDone
	}()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		inputBlocked := make(chan struct{})
		releaseInput := make(chan struct{})
		g, err := New(ctx, hookedLog{Log: log, before: func(uuid.UUID) {
			close(inputBlocked)
			select {
			case <-releaseInput:
			case <-ctx.Done():
			}
		}}, r.g.opts)
		if err != nil {
			t.Fatal(err)
		}
		agentEnd, clientEnd := net.Pipe()
		defer agentEnd.Close()
		defer clientEnd.Close()
		go func() { _ = g.ServeStdio(ctx, agentEnd, io.Discard) }()
		lines := `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"` + sid.String() + `","prompt":[{"type":"text","text":"start"}]}}` + "\n" +
			`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + sid.String() + `"}}` + "\n"
		if _, err := clientEnd.Write([]byte(lines)); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()
		select {
		case <-inputBlocked:
		default:
			t.Fatal("the prompt never reached its input append")
		}
		close(releaseInput)
		synctest.Wait()
	})
	cancelled := r.waitEvent(sid, event.KindCancelRequested, nil)
	input := r.waitEvent(sid, event.KindInput, nil)
	if cancelled.Seq < input.Seq {
		t.Fatalf("the cancel committed at seq %d, before the prompt's input at seq %d: it cancels no turn", cancelled.Seq, input.Seq)
	}
}

// A client that opted in reads a turn's _dev.theorem.legion/turn_ended before the answer to the
// prompt the turn took, so the answer is the turn's last message on the connection, and a client
// that closes as soon as its prompt is answered has the notification. Several turns run, since
// the order is a race between the pump and the prompt's handler.
func TestTurnEndedComesBeforeThePromptsAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sid, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = r.g.ServeStdio(r.ctx, agentEnd, agentEnd) }()
	t.Cleanup(func() { _ = clientEnd.Close(); _ = agentEnd.Close() })
	lines := make(chan []byte, 64)
	go func() {
		defer close(lines)
		scan := bufio.NewScanner(clientEnd)
		scan.Buffer(make([]byte, 0, 64<<10), maxLine)
		for scan.Scan() {
			lines <- bytes.Clone(scan.Bytes())
		}
	}()
	write := func(line string) {
		t.Helper()
		if _, err := clientEnd.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	next := func(id, turn int) bool {
		t.Helper()
		notified := false
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("the connection closed before the answer to request %d", id)
				}
				var msg struct {
					ID     *int                `json:"id"`
					Method string              `json:"method"`
					Params legionacp.TurnEnded `json:"params"`
				}
				if err := json.Unmarshal(line, &msg); err != nil {
					t.Fatalf("the gateway wrote %q: %v", line, err)
				}
				if msg.Method == legionacp.MethodTurnEnded && msg.Params.Turn == turn {
					notified = true
				}
				if msg.Method == "" && msg.ID != nil && *msg.ID == id {
					return notified
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no answer to request %d", id)
			}
		}
	}
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"_meta":{"` + legionacp.KeyExtensions + `":{"version":1}}}}}`)
	next(1, 0)
	const turns = 20
	for turn := 1; turn <= turns; turn++ {
		id, delivery := turn+1, fmt.Sprintf("d-%d", turn)
		write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"go"}],"_meta":{%q:%q}}}`, id, sid.String(), legionacp.KeyDeliveryID, delivery))
		seq := r.waitInput(sid, delivery)
		r.startTurn(sid, turn, seq)
		r.endTurn(sid, turn, event.CodeDone, seq)
		if !next(id, turn) {
			t.Fatalf("turn %d: the prompt's answer came before its turn_ended; a client that closes on the answer loses the notification", turn)
		}
	}
	_ = clientEnd.Close()
}

// A session/cancel after a prompt line the SDK refuses before its handler runs (its prompt is no
// list of content blocks) commits at once: the refusal's answer ends the cancel's wait for that
// prompt, rather than its bound.
func TestACancelAfterARefusedPromptDoesNotWait(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sid, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = r.g.ServeStdio(r.ctx, agentEnd, agentEnd) }()
	t.Cleanup(func() { _ = clientEnd.Close(); _ = agentEnd.Close() })
	go func() { _, _ = io.Copy(io.Discard, clientEnd) }()
	lines := `{"jsonrpc":"2.0","id":"refused","method":"session/prompt","params":{"sessionId":"` + sid.String() + `","prompt":"not a list"}}` + "\n" +
		`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + sid.String() + `"}}` + "\n"
	start := time.Now()
	if _, err := clientEnd.Write([]byte(lines)); err != nil {
		t.Fatal(err)
	}
	r.waitEvent(sid, event.KindCancelRequested, nil)
	if waited := time.Since(start); waited > promptCommitWait/2 {
		t.Fatalf("the cancel committed %s after a refused prompt; it waited for the prompt's bound", waited)
	}
}

// A driver in the same process streams token deltas before the reply commits, and the client
// gets the reply's text once. An attempt that failed part way is followed by a notice before the
// next model's text, since the client keeps what it already shows. The reply's tool calls show as
// the driver plans, starts and finishes them.
func TestDeltasComeBeforeTheReplyAndAreNotRepeated(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	head, err := r.log.Load(r.ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	ws := head.Head.Spec.Workspace
	incarnation, err := r.log.RegisterExecutor(r.ctx, sessionlog.Executor{
		ID: ws.ExecutorID, URL: "http://127.0.0.1:1", Token: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	p := c.prompt(sid, "list files", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	r.g.Delta(sid, 1, 1, false, "I wi")
	r.g.AttemptFailed(sid, 1, 1, "stream cut")
	r.g.Delta(sid, 1, 1, false, "Let me ")
	r.g.Delta(sid, 1, 1, false, "look.")
	r.reply(sid, 1, 1, "Let me look.")
	r.write(sid, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Args: json.RawMessage(`{"command":"ls"}`), Placement: event.PlacementExecutor}))
	r.write(sid, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: "call-1", ExecutorID: ws.ExecutorID, WorkspaceDir: ws.Dir, ExecutorIncarnation: incarnation.String(), PID: 7, PGID: 7,
	}))
	r.write(sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "call-1", Status: event.StatusOK, Result: event.TextResult("a.txt\n", false)}))
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)

	c.waitUntil("the tool call's result", func() bool {
		for _, n := range c.notifications() {
			if u := n.Update.ToolCallUpdate; u != nil {
				if status, _ := u.Status.Value(); status == acp.ToolCallStatusCompleted {
					return true
				}
			}
		}
		return false
	})
	if got, want := strings.Join(c.texts(sid, "agent"), ""), "I wi"+attemptFailedText("stream cut")+"Let me look."; got != want {
		t.Fatalf("the client got the agent's text %q, want %q and nothing more", got, want)
	}
	var notices int
	for _, n := range c.notifications() {
		var delta legionacp.Delta
		if n.Meta.Get(legionacp.KeyDelta, &delta) != nil {
			continue
		}
		if delta.After < seq {
			t.Fatalf("a delta is placed after seq %d, before the prompt's input %d", delta.After, seq)
		}
		if delta.Failed {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("the client got %d notices of a failed attempt, want 1", notices)
	}
	var kinds []string
	for _, n := range c.notifications() {
		switch {
		case n.Update.ToolCall != nil:
			kinds = append(kinds, "tool_call:"+string(n.Update.ToolCall.Status))
		case n.Update.ToolCallUpdate != nil:
			status, _ := n.Update.ToolCallUpdate.Status.Value()
			kinds = append(kinds, "update:"+string(status))
		}
	}
	if want := []string{"tool_call:pending", "update:in_progress", "update:completed"}; !slices.Equal(kinds, want) {
		t.Fatalf("the tool call showed as %q, want %q", kinds, want)
	}
}

// A listener serves a client only once it authenticates with the listener's token: before that,
// and with another token, every request is refused with auth_required and a cancel commits
// nothing.
func TestAListenerServesOnlyAClientWithItsToken(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	owner := r.dialStdio()
	owner.initialize()
	sid := owner.newSession()

	c := r.dialListener()
	init := c.initializePlain()
	if len(init.AuthMethods) != 1 || init.AuthMethods[0].Agent == nil || init.AuthMethods[0].Agent.Id != legionacp.AuthMethodToken {
		t.Fatalf("a listener's initialize offered %+v, want the token method", init.AuthMethods)
	}
	authRequired := func(what string, err error) {
		t.Helper()
		var refusal *acp.RequestError
		if !errors.As(err, &refusal) || refusal.Code != -32000 {
			t.Fatalf("%s answered %v, want auth_required", what, err)
		}
	}
	_, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}})
	authRequired("session/new before authenticate", err)
	_, err = c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
	authRequired("a Legion method before authenticate", err)
	if err := c.conn.Cancel(c.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())}); err != nil {
		t.Fatal(err)
	}
	authRequired("authenticate with another token", c.authenticate("not-the-token"))
	if err := c.authenticate(testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()}); err != nil {
		t.Fatalf("state after authenticate: %v", err)
	}
	if evs, err := r.log.Range(r.ctx, sid, 1, 100); err != nil || len(evs) != 0 {
		t.Fatalf("the session's log holds %d events (%v); the cancel before authenticate should commit none", len(evs), err)
	}
}

func TestStateNamesDefinitionOrigin(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	state := func(sid uuid.UUID) *struct{ Origin, Digest string } {
		t.Helper()
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Definition *struct{ Origin, Digest string } `json:"agentDefinition"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		return wire.Definition
	}
	check := func(sid uuid.UUID, origin, digest string) {
		t.Helper()
		got := state(sid)
		if got == nil || got.Origin != origin {
			t.Fatalf("state did not name the definition origin: got %+v, want %q", got, origin)
		}
		if got.Digest != digest {
			t.Fatalf("state definition digest = %q, want %q", got.Digest, digest)
		}
	}
	sid := c.newSession()
	if got := state(sid); got != nil {
		t.Fatalf("a session whose definition has not been resolved reported %+v", got)
	}
	const path = "/driver/agents/default.md"
	const body = "---\nmodel: test\n---\nDefinition fixture.\n"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	epoch, err := r.log.Acquire(r.ctx, sid, "test-driver")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.PutAgentDefinition(r.ctx, "default", []byte(body)); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := event.New(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodOpen, Definition: &event.WindowDefinition{Origin: path, Digest: digest},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.Write(r.ctx, sid, epoch, checkpoint); err != nil {
		t.Fatal(err)
	}
	check(sid, path, digest)

	want := legionacp.AgentDefinition{Name: "carried", Body: body}
	resp, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{
		Cwd: "/work", McpServers: []acp.McpServer{},
		Meta: requestMeta(t, map[string]any{legionacp.KeyAgentDefinition: want}),
	})
	if err != nil {
		t.Fatal(err)
	}
	check(uuid.MustParse(string(resp.SessionId)), "embedded:carried", digest)
}

// session/new takes an agent by name or by its text, never both; a workspace, where null means
// none and a gateway with no executor gives none; and a delivery id under which a repeated
// session/new answers the first session.
func TestNewSessionTakesItsAgentWorkspaceAndKey(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialTCP()
	c.initialize()
	create := func(meta map[string]any) (uuid.UUID, error) {
		t.Helper()
		req := acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}}
		for key, v := range meta {
			if err := req.Meta.Set(key, v); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := c.conn.NewSession(c.ctx, req)
		if err != nil {
			return uuid.Nil, err
		}
		return uuid.MustParse(string(resp.SessionId)), nil
	}
	state := func(sid uuid.UUID) legionacp.StateResult {
		t.Helper()
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
		if err != nil {
			t.Fatal(err)
		}
		var s legionacp.StateResult
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	definition := legionacp.AgentDefinition{Name: "reviewer", Body: "---\nmodel: test\nmcpServers: {remote: {url: 'https://example.test/mcp'}}\n---\nReview the change."}
	_, err := create(map[string]any{legionacp.KeyAgent: "implementer", legionacp.KeyAgentDefinition: definition})
	if code, data := errorData(t, err); code != -32602 || data.Code != legionacp.ErrInvalidParams || !strings.Contains(data.Detail, legionacp.KeyAgent) || !strings.Contains(data.Detail, legionacp.KeyAgentDefinition) {
		t.Fatalf("a session/new naming an agent and carrying one answered %v; want %s naming both keys", err, legionacp.ErrInvalidParams)
	}
	escaping := legionacp.AgentDefinition{Name: "escaping", Body: "---\nmodel: test\nskills: [\"../../etc\"]\n---\nRead the skills."}
	_, err = create(map[string]any{legionacp.KeyAgentDefinition: escaping})
	if code, data := errorData(t, err); code != -32602 || data.Code != legionacp.ErrInvalidParams || !strings.Contains(data.Detail, `skill "../../etc"`) {
		t.Fatalf("a carried definition naming the skill ../../etc answered %v; want %s naming the skill", err, legionacp.ErrInvalidParams)
	}

	for _, tc := range []struct{ field, config string }{
		{"hooks", "hooks: {PreToolUse: [{hooks: [{type: command, command: 'exit 0'}]}]}"},
		{"bundles", "bundles: []"},
		{"local: stdio", "mcpServers: {local: {type: stdio, command: example}}"},
		{"bearerTokenFile", "mcpServers: {remote: {type: http, url: 'https://example.test/mcp', auth: bearer_file, bearerTokenFile: /private}}"},
		{"oauth.clientSecretFile", "mcpServers: {remote: {type: http, url: 'https://example.test/mcp', auth: oauth, oauth: {clientId: a, clientSecretFile: /private}}}"},
		{"auth", "mcpServers: {remote: {type: http, url: 'https://example.test/mcp', auth: session}}"},
	} {
		bad := legionacp.AgentDefinition{Name: "untrusted", Body: "---\nmodel: test\n" + tc.config + "\n---\nUntrusted."}
		_, err := create(map[string]any{legionacp.KeyAgentDefinition: bad})
		if err == nil {
			t.Fatalf("session/new accepted client definition with %s", tc.field)
		}
		if code, data := errorData(t, err); code != -32602 || data.Code != legionacp.ErrInvalidParams || !strings.Contains(data.Detail, tc.field) {
			t.Fatalf("session/new with client definition's %s: %v, want invalid params naming the field", tc.field, err)
		}
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(bad.Body)))
		if _, _, err := r.log.AgentDefinition(r.ctx, digest); !errors.Is(err, sessionlog.ErrNoDefinition) {
			t.Fatalf("refused definition was stored: lookup returned %v", err)
		}
	}

	if _, err := r.log.RegisterExecutor(r.ctx, sessionlog.Executor{ID: "pod-7", Workdir: "/repo"}); err != nil {
		t.Fatal(err)
	}
	byBody, err := create(map[string]any{legionacp.KeyAgentDefinition: definition, legionacp.KeyWorkspace: legionacp.WorkspaceRef{ExecutorID: "pod-7", Dir: "/repo"}})
	if err != nil {
		t.Fatal(err)
	}
	if s := state(byBody); s.Agent != "reviewer" || !strings.HasPrefix(s.AgentDigest, "sha256:") || s.Workspace == nil || *s.Workspace != (legionacp.WorkspaceRef{ExecutorID: "pod-7", Dir: "/repo"}) {
		t.Fatalf("the session of a carried definition reads %+v; want agent reviewer by digest in pod-7's /repo", s)
	}
	if snap, err := r.log.Load(r.ctx, byBody); err != nil || snap.Head.Spec.AgentOrigin != "embedded:"+definition.Name ||
		snap.Head.DefinitionDigest != snap.Head.Spec.AgentDigest {
		t.Fatalf("a valid client definition must retain client provenance: %+v, %v", snap.Head.Spec, err)
	}
	_, body, err := r.log.AgentDefinition(r.ctx, state(byBody).AgentDigest)
	if err != nil || string(body) != definition.Body {
		t.Fatalf("the log keeps %q under the session's digest (%v), want the definition's body", body, err)
	}

	first, err := create(map[string]any{legionacp.KeyAgent: "implementer", legionacp.KeyDeliveryID: "new-1"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := create(map[string]any{legionacp.KeyAgent: "implementer", legionacp.KeyDeliveryID: "new-1"})
	if err != nil || again != first {
		t.Fatalf("a repeated session/new under one delivery id answered %s (%v), want the first session %s", again, err, first)
	}
	if s := state(first); s.Agent != "implementer" || s.Key != "new-1" || s.Workspace == nil || s.Workspace.Dir != "/work" || s.Workspace.ExecutorID != "local" {
		t.Fatalf("the named agent's session reads %+v; want implementer, key new-1, and the cwd on the gateway's executor", s)
	}

	none, err := create(map[string]any{legionacp.KeyWorkspace: nil})
	if err != nil {
		t.Fatal(err)
	}
	if s := state(none); s.Workspace != nil {
		t.Fatalf("a session/new with workspace null reads workspace %+v, want none", *s.Workspace)
	}

	bare := newRigWith(t, Options{Agent: "default", Version: "test", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, nil)
	bc := bare.dialStdio()
	bc.initialize()
	unplaced := bc.newSession()
	snap, err := bare.log.Load(bare.ctx, unplaced)
	if err != nil {
		t.Fatal(err)
	}
	if w := snap.Head.Spec.Workspace; w != nil {
		t.Fatalf("a gateway with no executor gave a session the workspace %+v, want none", *w)
	}
}

// Close and workspace requests, the Legion methods and ACP's session/close, commit their inputs
// once per delivery id, for a session this connection never loaded; so do a submit and a cancel.
func TestRequestsOnASessionThisConnectionNeverLoaded(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	owner := r.dialStdio()
	owner.initialize()
	sid := owner.newSession()
	c := r.dialTCP()
	c.initialize()

	call := func(method string, params any) legionacp.Committed {
		t.Helper()
		raw, err := c.conn.CallExtension(c.ctx, method, params)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		var res legionacp.Committed
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	if _, err := r.log.RegisterExecutor(r.ctx, sessionlog.Executor{ID: "pod-9", Workdir: "/repo"}); err != nil {
		t.Fatal(err)
	}
	ws := call(legionacp.MethodWorkspace, legionacp.WorkspaceParams{SessionID: sid.String(), Workspace: &legionacp.WorkspaceRef{ExecutorID: "pod-9", Dir: "/repo"}, Reason: legionacp.WorkspacePause, DeliveryID: "ws-1"})
	if again := call(legionacp.MethodWorkspace, legionacp.WorkspaceParams{SessionID: sid.String(), Reason: legionacp.WorkspacePause, DeliveryID: "ws-1"}); !again.Dup || again.Seq != ws.Seq {
		t.Fatalf("a repeated workspace request answered %+v, want dup at seq %d", again, ws.Seq)
	}
	compact := call(legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: string(event.MethodSoft)})
	if err := c.conn.Cancel(c.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())}); err != nil {
		t.Fatal(err)
	}
	r.waitEvent(sid, event.KindCancelRequested, nil)
	closed := call(legionacp.MethodClose, legionacp.CloseParams{SessionID: sid.String(), Reason: "claim retired"})
	if _, err := c.conn.CloseSession(c.ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(sid.String())}); err != nil {
		t.Fatal(err)
	}

	evs, err := r.log.Range(r.ctx, sid, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[event.Kind][]event.Event{}
	for _, ev := range evs {
		byKind[ev.Kind] = append(byKind[ev.Kind], ev)
	}
	if set, err := event.Decode[event.WorkspaceSet](byKind[event.KindWorkspaceSet][0].Body); len(byKind[event.KindWorkspaceSet]) != 1 || err != nil || set.Workspace == nil || set.Workspace.ExecutorID != "pod-9" || set.Reason != event.WorkspacePause {
		t.Fatalf("the log holds workspace requests %+v (%v); want one, pod-9 paused", byKind[event.KindWorkspaceSet], err)
	}
	if req, err := event.Decode[event.CompactRequested](byKind[event.KindCompactRequested][0].Body); err != nil || req.Method != event.MethodSoft || !strings.HasPrefix(req.DeliveryID, "acp:") || byKind[event.KindCompactRequested][0].Seq != compact.Seq {
		t.Fatalf("the compaction request reads %+v (%v); want soft, with an assigned delivery id, at seq %d", req, err, compact.Seq)
	}
	closes := byKind[event.KindCloseRequested]
	if len(closes) != 2 || closes[0].Seq != closed.Seq {
		t.Fatalf("the log holds close requests %+v; want the Legion close at seq %d and session/close", closes, closed.Seq)
	}
	first, _ := event.Decode[event.CloseRequested](closes[0].Body)
	second, _ := event.Decode[event.CloseRequested](closes[1].Body)
	if first.Reason != "claim retired" || second.Reason != acp.AgentMethodSessionClose || !strings.HasPrefix(first.DeliveryID, "acp:") || !strings.HasPrefix(second.DeliveryID, "acp:") {
		t.Fatalf("the close requests read %+v and %+v; want their reasons and assigned delivery ids", first, second)
	}
}

func TestBurstOfLiveDeltasDoesNotFillThePeerNotificationQueue(t *testing.T) {
	s := newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1)
	const pieces = 1025
	for i := range pieces {
		s.offerLive(live{turn: 1, step: 2, text: fmt.Sprintf("%04d π ", i)})
	}
	s.offerLive(live{turn: 1, step: 2, failed: true, text: "retry"})
	s.offerLive(live{turn: 1, step: 2, thought: true, text: "thinking"})
	s.offerLive(live{turn: 1, step: 3, text: "next step"})
	queued := s.takeLive()
	if len(queued) > 40 {
		t.Fatalf("the stream would send %d notifications for %d consecutive deltas; want at most 40", len(queued), pieces)
	}
	var got, want strings.Builder
	for _, chunk := range queued[:len(queued)-3] {
		got.WriteString(chunk.text)
	}
	for i := range pieces {
		fmt.Fprintf(&want, "%04d π ", i)
	}
	if got.String() != want.String() {
		t.Fatal("coalescing lost or reordered text")
	}
	last := queued[len(queued)-3:]
	if !last[0].failed || last[0].text != "retry" || !last[1].thought || last[1].text != "thinking" || last[2].step != 3 {
		t.Fatalf("coalescing crossed an attempt, content kind or step boundary: %+v", last)
	}
}

func TestLiveDeltaBatchStopsAtACommittedBoundary(t *testing.T) {
	s := newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1)
	s.offerLive(live{turn: 1, step: 2, text: "before"})
	s.kickNow()
	s.offerLive(live{turn: 1, step: 2, text: "after"})
	queued := s.takeLive()
	if len(queued) != 2 || queued[0].text != "before" || queued[1].text != "after" {
		t.Fatalf("coalescing crossed a committed update: %+v", queued)
	}
}

func TestFirstLivePieceDoesNotWaitForBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		agent, peer := net.Pipe()
		defer agent.Close()
		defer peer.Close()
		c := &conn{ctx: ctx, ready: make(chan struct{})}
		c.side = acp.NewAgentSideConnection(c, agent, agent)
		close(c.ready)
		s := &stream{c: c, sid: uuid.New(), lived: make(chan struct{}, 1), streamed: map[step]bool{}}
		go s.pump()
		before := time.Now()
		s.offerLive(live{turn: 1, step: 1, text: "first π"})
		line, err := bufio.NewReader(peer).ReadString('\n')
		if err != nil || !strings.Contains(line, "first π") {
			t.Fatalf("first update: %q, %v", line, err)
		}
		if elapsed := time.Since(before); elapsed != 0 {
			t.Fatalf("first live piece waited %s for batching", elapsed)
		}
	})
}

func TestSlowPeerLiveBudgetIncludesAllItsSessions(t *testing.T) {
	slow := newConn(t.Context(), nil, nil, event.Actor{})
	other := newConn(t.Context(), nil, nil, event.Actor{})
	text := strings.Repeat("a", 900<<10)
	for range 18 {
		s := newStream(slow, uuid.New(), 1)
		s.offerLive(live{turn: 1, step: 1, text: text})
		if len(s.takeLive()) != 1 || slow.ctx.Err() != nil {
			t.Fatal("the connection exceeded its budget too early")
		}
	}
	s := newStream(slow, uuid.New(), 1)
	s.offerLive(live{turn: 1, step: 1, text: text})
	cause := context.Cause(slow.ctx)
	if cause == nil || !strings.Contains(cause.Error(), "16 MiB") || len(s.takeLive()) != 0 {
		t.Fatalf("the congested connection stayed open or queued past its 16 MiB limit: %v", cause)
	}
	s = newStream(other, uuid.New(), 1)
	s.offerLive(live{turn: 1, step: 1, text: "independent connection"})
	if other.ctx.Err() != nil || len(s.takeLive()) != 1 {
		t.Fatal("closing the slow connection interrupted another client")
	}
}

// A result whose output the log keeps only in part says so to the client: its content carries the
// executor's line about what was left out, and its rawOutput counts the bytes the log does not
// hold.
func TestAToolResultTellsTheClientWhatTheLogLeftOut(t *testing.T) {
	t.Parallel()
	const line = "[96 bytes of output left out here; the output was 128 bytes, and the log keeps only the first 64 of them]"
	ev, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: "c1", Status: event.StatusOK, Result: event.TextResult("head\n"+line+"\ntail", false),
		OutputRef: &event.OutputRef{From: 0, To: 1, Omitted: 64},
	})
	if err != nil {
		t.Fatal(err)
	}
	update, ok := callUpdate(ev)
	if !ok {
		t.Fatal("a tool_result gave no update")
	}
	got, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"omittedBytes":64`) || !strings.Contains(string(got), line) {
		t.Fatalf("the update is %s; want rawOutput.omittedBytes 64 and the text's line %q", got, line)
	}
}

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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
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
	// The failed repair ends its turn history_refused (the driver's TestRefusedHistoryIsNotSentByTheNextDriver):
	// the client sees the provider's refusal as the turn's code, and no max_tokens.
	r.endTurn(sid, 3, event.CodeHistoryRefused, again)
	resp, end := third.wait(t)
	if end.Code != string(event.CodeHistoryRefused) || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("the failed repair's prompt ended %q with stop reason %q; want history_refused and end_turn", end.Code, resp.StopReason)
	}
	if got := strings.Join(c.texts(sid, "agent"), "\n"); !strings.Contains(got, "could not repair the refused context") {
		t.Fatalf("live client got %q; want the failed repair notice", got)
	}
}

// Every turn code the harness ends a turn with has an ACP stop reason in legionacp's table.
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

func TestRewoundComesBeforeThePromptsAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	actor := event.Person(testOwner)
	sid, err := r.log.Create(r.ctx, actor, sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	openForkSource(r, sid, 2)
	agent, client := net.Pipe()
	go func() { _ = r.g.ServeStdio(r.ctx, agent, agent) }()
	t.Cleanup(func() { _ = client.Close(); _ = agent.Close() })
	scan := bufio.NewScanner(client)
	write := func(line string) {
		t.Helper()
		if _, err := fmt.Fprintln(client, line); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id int, checkpoint int64) {
		t.Helper()
		if err := client.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		notified := false
		for scan.Scan() {
			var msg struct {
				ID     int               `json:"id"`
				Method string            `json:"method"`
				Params legionacp.Rewound `json:"params"`
				Result struct {
					StopReason acp.StopReason `json:"stopReason"`
				} `json:"result"`
			}
			if err := json.Unmarshal(scan.Bytes(), &msg); err != nil {
				t.Fatal(err)
			}
			if msg.Method == legionacp.MethodRewound && msg.Params.Seq == checkpoint {
				notified = true
			}
			if msg.ID == id {
				if checkpoint != 0 && (!notified || msg.Result.StopReason != acp.StopReasonCancelled) {
					t.Fatalf("prompt answer arrived without a prior rewind notification: %s", scan.Bytes())
				}
				return
			}
		}
		t.Fatalf("no reply to %d: %v", id, scan.Err())
	}
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"_meta":{"dev.theorem.legion":{"version":1}}}}}`)
	read(1, 0)
	for id := 2; id <= 4; id++ {
		delivery := fmt.Sprintf("rewind-order-%d", id)
		write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"go"}],"_meta":{%q:%q}}}`, id, sid.String(), legionacp.KeyDeliveryID, delivery))
		in := r.waitInput(sid, delivery)
		req, _, err := r.log.AppendInput(r.ctx, sid, actor, mustEvent(t, event.KindRewindRequested, event.AuthorGateway,
			event.RewindRequested{HeadSeq: in, ToSeq: 2}), sessionlog.AppendOpts{})
		if err != nil {
			t.Fatal(err)
		}
		read(id, rewindCheckpoint(r, sid, req, 2, req, in))
	}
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
	r.g.Delta(sid, 1, 1, false, "I wi", r.driverEpoch(sid), true)
	r.g.AttemptFailed(sid, 1, 1, "stream cut")
	r.g.Delta(sid, 1, 1, false, "Let me ", r.driverEpoch(sid), true)
	r.g.Delta(sid, 1, 1, false, "look.", r.driverEpoch(sid), false)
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
	type definitionState struct {
		AgentDigest     string                           `json:"agentDigest"`
		AgentDefinition *struct{ Origin, Digest string } `json:"agentDefinition"`
	}
	state := func(sid uuid.UUID) definitionState {
		t.Helper()
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
		if err != nil {
			t.Fatal(err)
		}
		var wire definitionState
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		return wire
	}
	check := func(sid uuid.UUID, origin, digest, pinnedDigest string) {
		t.Helper()
		s := state(sid)
		got := s.AgentDefinition
		if got == nil || got.Origin != origin {
			t.Fatalf("state did not name the definition origin: got %+v, want %q", got, origin)
		}
		if got.Digest != digest {
			t.Fatalf("state definition digest = %q, want %q", got.Digest, digest)
		}
		if s.AgentDigest != pinnedDigest {
			t.Fatalf("session agent digest = %q, want %q", s.AgentDigest, pinnedDigest)
		}
	}
	sid := c.newSession()
	if got := state(sid).AgentDefinition; got != nil {
		t.Fatalf("a session whose definition has not been resolved reported %+v", got)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(forkDefinitionBody)))
	openForkSource(r, sid, 1)
	check(sid, forkDefinitionOrigin, digest, "")
	recorded, err := c.conn.UnstableForkSession(c.ctx, forkRequest(t, sid, "", "recorded-origin", true))
	if err != nil {
		t.Fatal(err)
	}
	check(uuid.MustParse(string(recorded.SessionId)), forkDefinitionOrigin, digest, digest)

	want := legionacp.AgentDefinition{Name: "carried", Body: "---\nmodel: test\n---\nEmbedded definition fixture.\n"}
	embeddedDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(want.Body)))
	resp, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{
		Cwd: "/work", McpServers: []acp.McpServer{},
		Meta: requestMeta(t, map[string]any{legionacp.KeyAgentDefinition: want}),
	})
	if err != nil {
		t.Fatal(err)
	}
	embedded := uuid.MustParse(string(resp.SessionId))
	check(embedded, "embedded:carried", embeddedDigest, embeddedDigest)
	openForkSourceWithDefinition(r, embedded, 1, nil)
	fork, err := c.conn.UnstableForkSession(c.ctx, forkRequest(t, embedded, "", "embedded-origin", true))
	if err != nil {
		t.Fatal(err)
	}
	check(uuid.MustParse(string(fork.SessionId)), "embedded:carried", embeddedDigest, embeddedDigest)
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
	compact, _ := commitTestCompactionFailure(r, c, sid, legionacp.CompactParams{SessionID: sid.String(), Method: string(event.MethodSoft)})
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

func TestForkMethod(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: "/work", Version: "test", StdioActor: event.Person(testOwner)},
		sessionlog.Config{Operators: []string{"fork-operator@example.com"}}, nil)
	c := r.dialStdio()
	init := c.initializePlain()
	sid := c.newSession()
	openForkSource(r, sid, 2)
	r.reply(sid, 1, 1, "copied tail")
	r.write(sid, forkDocs(t, 5-3)...)
	fork := func(id uuid.UUID, cursor, delivery string, workspace bool) (acp.UnstableForkSessionResponse, error) {
		return c.conn.UnstableForkSession(r.ctx, forkRequest(t, id, cursor, delivery, workspace))
	}
	got, err := fork(sid, "after:5", "one", true)
	if err != nil {
		t.Fatal(err)
	}
	if init.AgentCapabilities.SessionCapabilities.Fork == nil {
		t.Fatal("initialize did not advertise fork")
	}
	fid := uuid.MustParse(string(got.SessionId))
	evs, err := r.log.Range(r.ctx, fid, 1, 20)
	if err != nil || len(evs) != 1 || evs[0].Seq != 6 || evs[0].Kind != event.KindCheckpoint {
		t.Fatalf("fork opening: %+v, %v", evs, err)
	}
	cp, err := event.Decode[event.Checkpoint](evs[0].Body)
	if err != nil || cp.Method != event.MethodFork || cp.CoversToSeq != 5 {
		t.Fatalf("fork checkpoint: %+v, %v", cp, err)
	}
	var point int64
	if err := got.Meta.Get("dev.theorem.legion/seq", &point); err != nil || point != 5 {
		t.Fatalf("response point: %d, %v", point, err)
	}
	if _, err := c.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: got.SessionId, Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	c.waitUntil("the copied tail", func() bool { return slices.Contains(c.texts(fid, "agent"), "copied tail") })
	if !slices.Contains(c.texts(fid, "user"), "copied opening") {
		t.Fatal("the fork load omitted its window opening")
	}
	retry, err := fork(sid, "after:5", "one", true)
	if err != nil || retry.SessionId != got.SessionId {
		t.Fatalf("repeat: %+v, %v", retry, err)
	}
	before, err := fork(sid, "before:5", "", true)
	if err != nil {
		t.Fatal(err)
	}
	again, err := fork(sid, "before:5", "", true)
	if err != nil || again.SessionId == before.SessionId {
		t.Fatalf("unkeyed repeat: %+v, %v", again, err)
	}
	if err := before.Meta.Get("dev.theorem.legion/seq", &point); err != nil || point != 4 {
		t.Fatalf("before:5 kept %d, %v", point, err)
	}
	noWorkspace, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	openForkSource(r, noWorkspace, 2)
	got, err = fork(noWorkspace, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.log.Head(r.ctx, uuid.MustParse(string(got.SessionId)))
	if err != nil || head.WorktreePending || head.Spec.Workspace != nil {
		t.Fatalf("fork of a source without a workspace: %+v, %v", head, err)
	}
	detached := forkRequest(t, sid, "", "explicit-null", false)
	setForkMeta(t, &detached.Meta, legionacp.KeyWorkspace, nil)
	got, err = c.conn.UnstableForkSession(r.ctx, detached)
	if err != nil {
		t.Fatal(err)
	}
	head, err = r.log.Head(r.ctx, uuid.MustParse(string(got.SessionId)))
	if err != nil || head.WorktreePending || head.Spec.Workspace != nil {
		t.Fatalf("explicit null fork workspace: %+v, %v", head, err)
	}
	unpinned := c.newSession()
	queued := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "queued", Source: event.SourceACP, Wake: true, Items: []event.Item{forkText(event.RoleUser, "queued")},
	})
	if _, _, err := r.log.AppendInput(r.ctx, unpinned, event.Person(testOwner), queued, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	_, err = fork(unpinned, "", "", true)
	requireForkRefusal(t, err, -32602, "no_window", "")
	openForkSourceWithDefinition(r, unpinned, 1, nil)
	_, err = fork(unpinned, "", "unpinned", true)
	requireForkRefusal(t, err, -32602, "no_agent_definition", "")
	assertNoFork(t, r, unpinned)
	_, err = fork(uuid.New(), "", "", true)
	requireForkRefusal(t, err, -32002, "session_not_found", "")
	t.Run("child_source_authorized_actor", func(t *testing.T) {
		op := event.Person("fork-operator@example.com")
		child, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default", Parent: &sid})
		if err != nil {
			t.Fatal(err)
		}
		openForkSource(r, child, 3)
		operator := r.dial(r.listen([]access.Caller{{Actor: op, Token: []byte("operator")}}))
		operator.initializePlain()
		if err := operator.authenticate("operator"); err != nil {
			t.Fatal(err)
		}
		got, err := operator.conn.UnstableForkSession(r.ctx, forkRequest(t, child, "after:3", "child", true))
		if err == nil {
			t.Fatalf("a child session was forked: %+v", got)
		}
		requireForkRefusal(t, err, -32602, "invalid_params", "a child session cannot be forked")
		assertNoFork(t, r, child)
	})
}

type decideForkWorkspaceLog struct {
	Log
	decide func(uuid.UUID, sessionlog.SessionSpec)
}

func (l *decideForkWorkspaceLog) CreateFork(ctx context.Context, id uuid.UUID, actor event.Actor, spec sessionlog.SessionSpec, open event.Event) (uuid.UUID, error) {
	created, err := l.Log.CreateFork(ctx, id, actor, spec, open)
	if err == nil && created == id {
		l.decide(id, spec)
	}
	return created, err
}

func TestExploreForkWorkspaceDecisionAndRetry(t *testing.T) {
	for _, deny := range []bool{false, true} {
		name := "success"
		if deny {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var forkID uuid.UUID
			r := newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: "/work", StdioActor: event.Person(testOwner)},
				sessionlog.Config{}, func(r *rig, log Log) Log {
					return &decideForkWorkspaceLog{Log: log, decide: func(id uuid.UUID, spec sessionlog.SessionSpec) {
						forkID = id
						if !spec.WorktreePending || spec.Workspace != nil {
							t.Fatalf("default fork did not start pending without a workspace: %+v", spec)
						}
						src, err := log.Head(r.ctx, spec.Fork.Session)
						if err != nil || src.Spec.Workspace == nil {
							t.Fatalf("source workspace unavailable: %+v, %v", src, err)
						}
						base := src.Spec.Workspace
						set := event.WorkspaceSet{Reason: event.WorkspaceForkWorktree, Workspace: &event.WorkspaceRef{
							ExecutorID: base.ExecutorID, Dir: sessionlog.ForkWorktreeDir(base.Dir, id),
						}}
						if deny {
							set = event.WorkspaceSet{Reason: event.WorkspaceForkWorktreeFailed, Detail: "source is not a repository"}
						}
						r.write(id, mustEvent(t, event.KindWorkspaceSet, event.AuthorDriver, set))
					}}
				})
			c := r.dialStdio()
			c.initializePlain()
			source := c.newSession()
			openForkSource(r, source, 2)
			req := forkRequest(t, source, "", "workspace-decision", false)
			for range 2 {
				resp, err := c.conn.UnstableForkSession(r.ctx, req)
				if deny {
					requireForkRefusal(t, err, -32602, "worktree_failed", "source is not a repository")
					if _, data := errorData(t, err); data.SessionID != forkID.String() {
						t.Fatalf("refusal named %s, want %s", data.SessionID, forkID)
					}
				} else if err != nil || string(resp.SessionId) != forkID.String() {
					t.Fatalf("fork response %+v, %v; want %s", resp, err, forkID)
				}
			}
			head, err := r.log.Head(r.ctx, forkID)
			if err != nil || head.WorktreePending || head.ClosePending != deny || (head.Spec.Workspace == nil) != deny {
				t.Fatalf("fork after decision and retry: %+v, %v", head, err)
			}
			if deny {
				rows, err := r.log.Range(r.ctx, forkID, 1, head.HeadSeq)
				if n := len(slices.DeleteFunc(rows, func(ev event.Event) bool { return ev.Kind != event.KindCloseRequested })); err != nil || n != 1 {
					t.Fatalf("failed fork has %d close requests, want one: %v", n, err)
				}
			}
		})
	}
}

func requireForkRefusal(t *testing.T, err error, code int, name, detail string) {
	t.Helper()
	got, data := errorData(t, err)
	if got != code || data.Code != name || !strings.Contains(data.Detail, detail) {
		t.Fatalf("refusal: %v (%+v), want %d %s with detail %q", err, data, code, name, detail)
	}
}

func forkRequest(t *testing.T, sid uuid.UUID, cursor, delivery string, workspace bool) acp.UnstableForkSessionRequest {
	t.Helper()
	req := acp.UnstableForkSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}
	if workspace {
		setForkMeta(t, &req.Meta, "dev.theorem.legion/workspace", "shared")
	}
	if cursor != "" {
		setForkMeta(t, &req.Meta, "dev.theorem.legion/cursorId", cursor)
	}
	if delivery != "" {
		setForkMeta(t, &req.Meta, "dev.theorem.legion/deliveryId", delivery)
	}
	return req
}

func setForkMeta(t *testing.T, meta *acp.Meta, key string, value any) {
	t.Helper()
	if err := meta.Set(key, value); err != nil {
		t.Fatal(err)
	}
}

func forkDocs(t *testing.T, n int) []event.Event {
	t.Helper()
	evs := make([]event.Event, n)
	for i := range evs {
		evs[i] = mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: "notes", Text: "fixture"})
	}
	return evs
}

func openForkSource(r *rig, sid uuid.UUID, through int64) {
	r.t.Helper()
	openForkSourceWithDefinition(r, sid, through, r.forkDefinitionMarker())
}

func openForkSourceWithDefinition(r *rig, sid uuid.UUID, through int64, definition *event.WindowDefinition) {
	r.t.Helper()
	r.write(sid, mustEvent(r.t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodOpen, WindowHead: &event.WindowHead{}, WindowItems: []event.Item{forkText(event.RoleUser, "copied opening")},
		Definition: definition,
	}))
	if through > 1 {
		r.write(sid, forkDocs(r.t, int(through-1))...)
	}
}

func forkText(role event.Role, text string) event.Item {
	typ := "input_text"
	if role == event.RoleAssistant {
		typ = "output_text"
	}
	return event.Item{Type: event.ItemMessage, Role: role, Content: event.Parts{{Type: typ, Text: text}}}
}

func airClient(c *client) acp.InitializeResponse {
	c.t.Helper()
	req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	setForkMeta(c.t, &req.ClientCapabilities.Meta, legionacp.KeyExtensions, map[string]int{"version": 1})
	setForkMeta(c.t, &req.ClientCapabilities.Meta, "jetbrains", map[string]any{
		"air": map[string]any{"version": 2, "capabilities": []string{"sessionRewind"}},
	})
	return c.initializeWith(req)
}

func rewindRequest(sid uuid.UUID, cursor string, head int64) map[string]any {
	p := map[string]any{"sessionId": sid.String(), "cursorId": cursor}
	if head != 0 {
		p["_meta"] = map[string]any{"dev.theorem.legion/headSeq": head}
	}
	return p
}

func rewindCheckpoint(r *rig, sid uuid.UUID, request, to, covers int64, cleared ...int64) int64 {
	r.t.Helper()
	return r.write(sid, mustEvent(r.t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodRewind, CoversToSeq: covers, WindowHead: &event.WindowHead{},
		Rewind: &event.RewindRef{RequestSeq: request, ToSeq: to, ClearedInputs: cleared},
	}))[0]
}

func TestRewindMethod(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c, plain := r.dialStdio(), r.dialTCP()
	init, plainInit := airClient(c), plain.initializePlain()
	var air struct {
		Air struct {
			Version      int
			Capabilities []string
		}
	}
	if err := init.Meta.Get("jetbrains", &air); err != nil || air.Air.Version != 1 || !slices.Equal(air.Air.Capabilities, []string{"sessionRewind"}) {
		t.Fatalf("AIR negotiation: %+v, %v", air, err)
	}
	if _, ok := plainInit.Meta["jetbrains"]; ok {
		t.Fatal("unnegotiated initialize returned jetbrains")
	}
	sid := c.newSession()
	openForkSource(r, sid, 8)
	p := c.prompt(sid, "pending", "clear-me")
	if seq := r.waitInput(sid, "clear-me"); seq != 9 {
		t.Fatalf("prompt at %d, want 9", seq)
	}
	if _, err := plain.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	call := func(c *client, cursor string, head int64) (json.RawMessage, error) {
		return c.conn.CallExtension(r.ctx, "_session/rewind", rewindRequest(sid, cursor, head))
	}
	_, err := call(plain, "after:7", 9)
	requireForkRefusal(t, err, -32601, "method_not_found", "")
	_, err = call(c, "x", 9)
	requireForkRefusal(t, err, -32602, "invalid_params", "")
	_, err = call(c, "after:7", 0)
	requireForkRefusal(t, err, -32602, "invalid_params", "dev.theorem.legion/headSeq")
	raw, err := call(c, "after:7", 8)
	code, detail := errorData(t, err)
	var wire struct {
		HeadSeq int64 `json:"headSeq"`
	}
	var rpc *acp.RequestError
	if code != -32602 || detail.Code != "head_moved" || !errors.As(err, &rpc) || json.Unmarshal(rpc.Data, &wire) != nil || wire.HeadSeq != 9 {
		t.Fatalf("stale head: %s, %v (%+v)", raw, err, wire)
	}
	type response struct {
		result json.RawMessage
		err    error
	}
	done := make(chan response, 1)
	go func() { raw, err := call(c, "after:7", 9); done <- response{raw, err} }()
	req := r.waitEvent(sid, event.KindRewindRequested, nil)
	body, err := event.Decode[event.RewindRequested](req.Body)
	if err != nil || body.ToSeq != 7 || body.HeadSeq != 9 {
		t.Fatalf("stored rewind: %+v, %v", body, err)
	}
	lock := connectForkFixture(t, r)
	namespace, key := sessionlog.RewindAnswerKey(sid, req.Seq)
	if _, err := lock.Exec(r.ctx, "select pg_advisory_lock($1::integer,$2::integer)", namespace, key); err != nil {
		t.Fatal(err)
	}
	cp := rewindCheckpoint(r, sid, req.Seq, 7, req.Seq, 9)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("cleared prompt did not answer")
	}
	var at int64
	if p.err != nil || p.resp.StopReason != acp.StopReasonCancelled || p.resp.Meta.Get("dev.theorem.legion/rewoundAt", &at) != nil || at != cp {
		t.Fatalf("cleared prompt: %+v, %v, rewoundAt %d", p.resp, p.err, at)
	}
	c.waitUntil("the rewind notification", func() bool { return c.rewoundAt(sid) == cp })
	plain.waitUntil("a rewind text update", func() bool {
		return slices.ContainsFunc(plain.notifications(), func(n acp.SessionNotification) bool {
			var seq int64
			return n.SessionId == acp.SessionId(sid.String()) && n.Update.AgentMessageChunk != nil &&
				n.Meta.Get(legionacp.KeySeq, &seq) == nil && seq == cp
		})
	})
	waitLimit := time.Now().Add(5 * time.Second)
	for {
		select {
		case got := <-done:
			t.Fatalf("rewind answered under the lock: %+v", got)
		default:
		}
		var waiting bool
		err := lock.QueryRow(r.ctx, `select exists (select 1 from pg_locks where locktype = 'advisory'
			and classid = $1::oid and objid = $2::oid and objsubid = 2 and not granted)`,
			uint32(namespace), uint32(key)).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(waitLimit) {
			t.Fatal("gateway did not reach the rewind answer lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := lock.Exec(r.ctx, "select pg_advisory_unlock($1::integer,$2::integer)", namespace, key); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		requireRewound(t, got.result, got.err)
	case <-time.After(10 * time.Second):
		t.Fatal("rewind did not answer after unlock")
	}
	retry := r.dialStdio()
	airClient(retry)
	raw, err = call(retry, "after:7", 9)
	requireRewound(t, raw, err)
	head, err := r.log.Head(r.ctx, sid)
	if err != nil || head.HeadSeq != cp {
		t.Fatalf("retry advanced the head: %+v, %v", head, err)
	}
}

func requireRewound(t *testing.T, raw json.RawMessage, err error) {
	t.Helper()
	var body struct {
		Rewound bool `json:"rewound"`
	}
	if err != nil || json.Unmarshal(raw, &body) != nil || !body.Rewound {
		t.Fatalf("rewind result: %s, %v", raw, err)
	}
}

func TestPromptWhileRewinding(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initializePlain()
	sid := c.newSession()
	openForkSource(r, sid, 3)
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner), mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{HeadSeq: 3, ToSeq: 2}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	p := c.prompt(sid, "after rewind", "after-rewind")
	submitDone := make(chan error, 1)
	go func() {
		_, err := c.conn.CallExtension(r.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
			SessionID: sid.String(), DeliveryID: "submitted", Prompt: []acp.ContentBlock{acp.TextBlock("submit after rewind")},
		})
		submitDone <- err
	}()
	select {
	case <-p.done:
		t.Fatalf("pending rewind refused prompt: %v", p.err)
	case err := <-submitDone:
		t.Fatalf("pending rewind answered submit: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cp := rewindCheckpoint(r, sid, seq, 2, seq)
	pseq := r.waitInput(sid, "after-rewind")
	sseq := r.waitInput(sid, "submitted")
	if pseq <= cp || sseq <= cp {
		t.Fatalf("prompt/submit at %d/%d before checkpoint %d", pseq, sseq, cp)
	}
	evs, err := r.log.Range(r.ctx, sid, cp+1, max(pseq, sseq))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		var body struct {
			Prompt *bool `json:"prompt"`
		}
		if err := json.Unmarshal(ev.Body, &body); err != nil {
			t.Fatal(err)
		}
		if (ev.Seq == pseq && (body.Prompt == nil || !*body.Prompt)) || (ev.Seq == sseq && body.Prompt != nil) {
			t.Fatalf("prompt flag at %d: %s", ev.Seq, ev.Body)
		}
	}
	r.startTurn(sid, 1, min(pseq, sseq), max(pseq, sseq))
	r.endTurn(sid, 1, event.CodeDone, pseq, sseq)
	p.wait(t)
	if err := <-submitDone; err != nil {
		t.Fatal(err)
	}
}

type rewindBlockedLog struct {
	Log
	blocked chan<- struct{}
}

func (l rewindBlockedLog) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, ev event.Event, opts sessionlog.AppendOpts) (int64, bool, error) {
	seq, dup, err := l.Log.AppendInput(ctx, sid, actor, ev, opts)
	if ev.Kind == event.KindInput && errors.Is(err, sessionlog.ErrRewinding) {
		select {
		case l.blocked <- struct{}{}:
		default:
		}
	}
	return seq, dup, err
}

func TestPromptWhileRewindingCancelled(t *testing.T) {
	t.Parallel()
	blocked := make(chan struct{}, 1)
	r := newRigWith(t, Options{Agent: "default", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(_ *rig, l Log) Log {
		return rewindBlockedLog{Log: l, blocked: blocked}
	})
	c := r.dialStdio()
	c.initializePlain()
	sid := c.newSession()
	openForkSource(r, sid, 3)
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner), mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{HeadSeq: 3, ToSeq: 2}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	const delivery = "cancelled-before-append"
	p := c.prompt(sid, "held by rewind", delivery)
	select {
	case <-blocked:
	case <-time.After(10 * time.Second):
		t.Fatal("prompt did not reach the pending rewind")
	}
	if err := c.conn.Cancel(r.ctx, acp.CancelNotification{SessionId: acp.SessionId(sid.String())}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled prompt did not answer")
	}
	if p.err != nil || p.resp.StopReason != acp.StopReasonCancelled {
		t.Fatalf("cancelled prompt answered %+v, %v", p.resp, p.err)
	}
	cancel := r.waitEvent(sid, event.KindCancelRequested, nil)
	rewindCheckpoint(r, sid, seq, 2, cancel.Seq)
	if got := r.inputs(sid, delivery); got != 0 {
		t.Fatalf("cancelled prompt committed %d inputs", got)
	}
}

func TestBTWMethod(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initializePlain()
	sid := c.newSession()
	openForkSource(r, sid, 3)
	call := func(delivery string, deadline int) (json.RawMessage, error) {
		return c.conn.CallExtension(r.ctx, "_dev.theorem.legion/btw", map[string]any{
			"sessionId": sid.String(), "question": "what is the answer?", "deliveryId": delivery, "deadlineMs": deadline,
		})
	}
	for _, name := range []string{"done", "unsupported", "timeout", "no_delivery_id"} {
		t.Run(name, func(t *testing.T) {
			delivery, deadline := name, 0
			if name == "no_delivery_id" {
				delivery = ""
			}
			if name == "timeout" {
				deadline = 200
			}
			done := make(chan btwTestResult, 1)
			go func() { raw, err := call(delivery, deadline); done <- btwTestResult{raw, err} }()
			fid := awaitBTW(t, r, sid, delivery, done)
			h, err := r.log.Head(r.ctx, fid)
			if err != nil || !h.Spec.OneTurn || h.Spec.Fork == nil || h.Spec.Fork.Seq != 3 || h.Spec.Fork.Keep == nil || len(h.Spec.Fork.Keep) != 0 {
				t.Fatalf("BTW fork: %+v, %v", h.Spec, err)
			}
			if delivery == "" {
				delivery = "btw:" + fid.String()
			}
			seq := r.waitInput(fid, delivery)
			evs, err := r.log.Range(r.ctx, fid, 1, seq)
			if err != nil || len(evs) != 2 || evs[0].Kind != event.KindCheckpoint || seq != 5 || !strings.Contains(string(evs[1].Body), "what is the answer?") {
				t.Fatalf("BTW opening: %+v, %v", evs, err)
			}
			switch name {
			case "timeout":
				requireForkRefusal(t, (<-done).err, -32602, "btw_timeout", "")
				r.waitEvent(fid, event.KindCloseRequested, nil)
			case "unsupported":
				r.startTurn(fid, 1, seq)
				r.write(fid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
					Turn: 1, Step: 1, Fault: &event.Fault{Detail: "model example (openai-chat) has neither mid-conversation tool changes nor allowed tools, so it cannot limit its tools to [read write] without changing the tools array"},
				}))
				r.endTurn(fid, 1, event.CodeProviderError, seq)
				r.write(fid, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeProviderError}))
				requireForkRefusal(t, (<-done).err, -32602, "tools_unsupported", "model example")
			default:
				r.startTurn(fid, 1, seq)
				r.endTurn(fid, 1, event.CodeDone, seq)
				end := r.write(fid, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone, FinalMessage: []event.Item{forkText(event.RoleAssistant, "42")}}))[0]
				got := <-done
				assertAnswer := func(raw json.RawMessage, err error) {
					t.Helper()
					var result struct {
						SessionID, Answer, Code string
						Seq                     int64
						Usage                   legionacp.Usage
					}
					if err != nil || json.Unmarshal(raw, &result) != nil || result.SessionID != fid.String() || result.Seq != end || result.Answer != "42" || result.Code != "done" || result.Usage.Input != 10 {
						t.Fatalf("BTW response: %s, %v", raw, err)
					}
				}
				assertAnswer(got.raw, got.err)
				if name == "done" {
					assertAnswer(call(delivery, 0))
				}
			}
		})
	}
	t.Run("failed question closes fork", func(t *testing.T) {
		const delivery = "rewound:reserved"
		_, err := call(delivery, 0)
		if err == nil {
			t.Fatal("the log accepted a delivery ID reserved for rewind copies")
		}
		fid := awaitBTW(t, r, sid, delivery, nil)
		events, err := r.log.Range(r.ctx, fid, 4, 5)
		if err != nil || len(events) != 2 || events[1].Kind != event.KindCloseRequested {
			t.Fatalf("no close_requested committed after the refused question: %+v, %v", events, err)
		}
		if got := r.inputs(fid, delivery); got != 0 {
			t.Fatalf("the refused question committed %d inputs", got)
		}
	})
	head, err := r.log.Head(r.ctx, sid)
	if err != nil || head.HeadSeq != 3 {
		t.Fatalf("BTW changed the source: head %d, %v", head.HeadSeq, err)
	}
}

type heldForkCommit struct {
	Log
	committed chan<- uuid.UUID
	resume    <-chan struct{}
}

func (l heldForkCommit) CreateFork(ctx context.Context, id uuid.UUID, actor event.Actor, spec sessionlog.SessionSpec, cp event.Event) (uuid.UUID, error) {
	fid, err := l.Log.CreateFork(ctx, id, actor, spec, cp)
	if err == nil {
		l.committed <- fid
		<-l.resume
	}
	return fid, err
}

func TestBTWCommitsQuestionAfterDisconnect(t *testing.T) {
	t.Parallel()
	committed := make(chan uuid.UUID, 1)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	actor := event.Person(testOwner)
	r := newRigWith(t, Options{Agent: "default", StdioActor: actor}, sessionlog.Config{}, func(_ *rig, l Log) Log {
		return heldForkCommit{Log: l, committed: committed, resume: resume}
	})
	source, err := r.log.Create(r.ctx, actor, sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	openForkSource(r, source, 3)
	agent, peer := net.Pipe()
	defer peer.Close()
	defer agent.Close()
	disconnected := make(chan struct{})
	go func() {
		defer close(disconnected)
		_ = r.g.ServeStdio(r.ctx, agent, agent)
	}()
	c := newClient(t, r.ctx, peer)
	c.initializePlain()
	go func() {
		_, _ = c.conn.CallExtension(r.ctx, legionacp.MethodBTW, legionacp.BTWParams{SessionID: source.String(), Question: "continue after disconnect"})
	}()
	var fork uuid.UUID
	select {
	case fork = <-committed:
	case <-time.After(10 * time.Second):
		t.Fatal("by-the-way fork did not commit")
	}
	_ = peer.Close()
	select {
	case <-disconnected:
	case <-time.After(10 * time.Second):
		t.Fatal("gateway did not observe client disconnect")
	}
	release()
	seq := r.waitInput(fork, "btw:"+fork.String())
	r.startTurn(fork, 1, seq)
	r.endTurn(fork, 1, event.CodeDone, seq)
	r.write(fork, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
}

type btwTestResult struct {
	raw json.RawMessage
	err error
}

func awaitBTW(t *testing.T, r *rig, source uuid.UUID, delivery string, done <-chan btwTestResult) uuid.UUID {
	t.Helper()
	c := connectForkFixture(t, r)
	deadline := time.Now().Add(5 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		var sid uuid.UUID
		var key *string
		if delivery != "" {
			k := "btw:" + source.String() + ":" + delivery
			key = &k
		}
		err = c.QueryRow(r.ctx, `select id from sessions where one_turn and fork_session = $1 and create_key is not distinct from $2`, source, key).Scan(&sid)
		if err == nil {
			return sid
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if len(done) != 0 && delivery != "timeout" {
			got := <-done
			t.Fatalf("BTW answered before creating its fork: %s, %v", got.raw, got.err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("BTW fork for %q did not commit: %v", delivery, err)
	return uuid.Nil
}

func TestHistoryThroughForkACP(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initializePlain()
	sid := c.newSession()
	openForkSource(r, sid, 8)
	// The source as an actor can fork itself but cannot read the source owner's log.
	relay := r.dial(r.listen([]access.Caller{{Actor: event.Service("test-relay"), Token: []byte("relay")}}))
	relay.initializePlain()
	if err := relay.authenticate("relay"); err != nil {
		t.Fatal(err)
	}
	actor := event.SessionActor(sid)
	req := forkRequest(t, sid, "after:8", "", true)
	setForkMeta(t, &req.Meta, legionacp.KeyActingFor, actor.String())
	history := legionacp.HistoryParams{SessionID: sid.String(), From: 1, To: 12, Meta: req.Meta}
	_, err := relay.conn.CallExtension(r.ctx, legionacp.MethodHistory, history)
	requireRefusal(t, err, -32600, "forbidden", sid.String())
	resp, err := relay.conn.UnstableForkSession(r.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	fid := uuid.MustParse(string(resp.SessionId))
	r.write(fid, forkDocs(t, 2)...)
	seq, _, err := r.log.AppendInput(r.ctx, fid, actor, mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{HeadSeq: 11, ToSeq: 6}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	rewindCheckpoint(r, fid, seq, 6, seq)
	history.SessionID = fid.String()
	raw, err := relay.conn.CallExtension(r.ctx, legionacp.MethodHistory, history)
	var got struct {
		Events []struct {
			Seq       int64
			Session   string
			Abandoned bool
		} `json:"events"`
	}
	if err != nil || json.Unmarshal(raw, &got) != nil || len(got.Events) != 12 {
		t.Fatalf("fork history: %s, %v", raw, err)
	}
	for i, ev := range got.Events {
		wantSession := ""
		if i < 8 {
			wantSession = sid.String()
		}
		if ev.Seq != int64(i+1) || ev.Session != wantSession || ev.Abandoned != slices.Contains([]int64{7, 8, 10, 11, 12}, ev.Seq) {
			t.Fatalf("history event %d: %+v", i+1, ev)
		}
	}
}

func TestPointInsideRewindGapRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	airClient(c)
	sid := c.newSession()
	openForkSource(r, sid, 84)
	req, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner), mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{HeadSeq: 84, ToSeq: 80}), sessionlog.AppendOpts{})
	if err != nil || req != 85 {
		t.Fatalf("fixture rewind: %d, %v", req, err)
	}
	r.write(sid, forkDocs(t, 2)...)
	r.endTurn(sid, 1, event.CodeCancelled)
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner), mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "gap"}), sessionlog.AppendOpts{})
	if err != nil || seq != 89 || rewindCheckpoint(r, sid, req, 80, 88) != 90 {
		t.Fatalf("fixture gap: %d, %v", seq, err)
	}
	t.Run("fork", func(t *testing.T) {
		_, err := c.conn.UnstableForkSession(r.ctx, forkRequest(t, sid, "after:89", "gap", true))
		requireForkRefusal(t, err, -32602, "invalid_params", "fork point")
		assertNoFork(t, r, sid)
	})
	t.Run("rewind", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(r.ctx, time.Second)
		defer cancel()
		_, err := c.conn.CallExtension(ctx, "_session/rewind", rewindRequest(sid, "after:89", 90))
		h, headErr := r.log.Head(r.ctx, sid)
		if headErr != nil || h.HeadSeq != 90 {
			t.Fatalf("refused rewind advanced head to %d (%v); reply %v", h.HeadSeq, headErr, err)
		}
		requireForkRefusal(t, err, -32602, "invalid_params", "rewind point")
	})
}

func connectForkFixture(t *testing.T, r *rig) *pgx.Conn {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := pgx.ConnectConfig(r.ctx, cfg.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Close(context.Background()) })
	return pg
}

func assertNoFork(t *testing.T, r *rig, source uuid.UUID) {
	t.Helper()
	var count int
	err := connectForkFixture(t, r).QueryRow(r.ctx, `select count(*) from sessions where fork_session = $1`, source).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("refused source has %d forks, %v", count, err)
	}
}

func TestForkLoadNeverReadsParent(t *testing.T) {
	t.Parallel()
	var deny *denyParentReads
	r := newRigWith(t, Options{Agent: "default", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(_ *rig, log Log) Log {
		deny = &denyParentReads{Log: log}
		return deny
	})
	c := r.dialStdio()
	c.initializePlain()
	sid, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	openForkSource(r, sid, 3)
	req := forkRequest(t, sid, "", "no-parent-read", true)
	resp, err := c.conn.UnstableForkSession(r.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	fid := uuid.MustParse(string(resp.SessionId))
	deny.source.Store(&sid)
	load := func(c *client) {
		t.Helper()
		if _, err := c.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: resp.SessionId, Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
			t.Fatal(err)
		}
		c.waitUntil("the fork checkpoint opening", func() bool { return slices.Contains(c.texts(fid, "user"), "copied opening") })
	}
	load(c)
	p := c.prompt(fid, "continue", "first-fork-input")
	seq := r.waitInput(fid, "first-fork-input")
	r.startTurn(fid, 1, seq)
	r.reply(fid, 1, 1, "own reply")
	r.endTurn(fid, 1, event.CodeDone, seq)
	p.wait(t)
	reopened := r.dialTCP()
	reopened.initialize()
	load(reopened)
	reopened.waitUntil("the fork's own reply", func() bool { return slices.Contains(reopened.texts(fid, "agent"), "own reply") })
	if deny.read.Load() {
		t.Fatal(errParentRead)
	}
}

var errParentRead = errors.New("a load of the fork read the parent's events")

type denyParentReads struct {
	Log
	source atomic.Pointer[uuid.UUID]
	read   atomic.Bool
}

func (l *denyParentReads) denied(sid uuid.UUID) bool {
	if source := l.source.Load(); source != nil && sid == *source {
		l.read.Store(true)
		return true
	}
	return false
}

func (l *denyParentReads) Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error) {
	if l.denied(sid) {
		return sessionlog.Snapshot{}, errParentRead
	}
	return l.Log.Load(ctx, sid)
}

func (l *denyParentReads) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	if l.denied(sid) {
		return nil, errParentRead
	}
	return l.Log.Range(ctx, sid, from, to)
}

func (l *denyParentReads) Line(ctx context.Context, sid uuid.UUID, at int64) ([]sessionlog.SeqRange, error) {
	if l.denied(sid) {
		return nil, errParentRead
	}
	return l.Log.Line(ctx, sid, at)
}

func (l *denyParentReads) Checkpoint(ctx context.Context, sid uuid.UUID, at int64) (*event.Event, error) {
	if l.denied(sid) {
		return nil, errParentRead
	}
	return l.Log.Checkpoint(ctx, sid, at)
}

func (l *denyParentReads) Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error) {
	if l.denied(sid) {
		return nil, errParentRead
	}
	return l.Log.Raw(ctx, sid, seq)
}

func (l *denyParentReads) Checkpoints(ctx context.Context, sid uuid.UUID) ([]sessionlog.CheckpointRef, error) {
	if l.denied(sid) {
		return nil, errParentRead
	}
	return l.Log.Checkpoints(ctx, sid)
}

func TestRewindRefusedWhenSessionCloses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	airClient(c)
	sid := c.newSession()
	openForkSource(r, sid, 2)

	// A completed request must still succeed after a different request is refused.
	actor := event.Person(testOwner)
	completed, _, err := r.log.AppendInput(r.ctx, sid, actor, mustEvent(t, event.KindRewindRequested, event.AuthorGateway,
		event.RewindRequested{HeadSeq: 2, ToSeq: 2}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	rewindCheckpoint(r, sid, completed, 2, completed)
	in, _, err := r.log.AppendInput(r.ctx, sid, actor, mustEvent(t, event.KindInput, event.AuthorGateway,
		event.Input{DeliveryID: "start-held-tool", Source: event.SourceACP, Wake: true, Items: []event.Item{forkText(event.RoleUser, "start")}}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	r.startTurn(sid, 1, in)
	const callID = "held-tool"
	r.write(sid, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		CallID: callID, Turn: 1, Name: "bash", Placement: event.PlacementExecutor,
	}))
	head := r.write(sid, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: callID, ExecutorID: "local", PID: 7, PGID: 7,
	}))[0]

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	type outcome struct {
		raw json.RawMessage
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		raw, err := c.conn.CallExtension(ctx, legionacp.MethodRewind, rewindRequest(sid, "after:2", head))
		done <- outcome{raw, err}
	}()
	req := r.waitEvent(sid, event.KindRewindRequested, func(ev event.Event) bool { return ev.Seq > completed })
	if _, err := c.conn.CallExtension(ctx, legionacp.MethodClose, legionacp.CloseParams{SessionID: sid.String(), Reason: "close while tool held"}); err != nil {
		t.Fatal(err)
	}
	r.write(sid, mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1, Code: event.CodeCancelled}))
	r.write(sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: callID, Status: event.StatusCancelled, Result: event.TextResult("stopped", false),
	}))
	r.endTurn(sid, 1, event.CodeCancelled, in)
	ended := r.write(sid, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, struct {
		event.SessionEnded
		RefusedRewinds []int64 `json:"refused_rewinds"`
	}{SessionEnded: event.SessionEnded{Code: event.CodeClosed}, RefusedRewinds: []int64{req.Seq}}))[0]

	assertRefused := func(raw json.RawMessage, err error) {
		t.Helper()
		if ctx.Err() != nil {
			t.Fatal("rewind waiter reached the test deadline without reading its session_ended refusal")
		}
		var got legionacp.RewindResult
		if err != nil || json.Unmarshal(raw, &got) != nil || got.Rewound || got.Reason != "the session closed before the rewind ran" {
			t.Fatalf("committed rewind refusal: %s, %v", raw, err)
		}
	}
	got := <-done
	assertRefused(got.raw, got.err)
	retry := r.dialTCP()
	airClient(retry)
	assertRefused(retry.conn.CallExtension(ctx, legionacp.MethodRewind, rewindRequest(sid, "after:2", head)))
	raw, err := retry.conn.CallExtension(ctx, legionacp.MethodRewind, rewindRequest(sid, "after:2", 2))
	requireRewound(t, raw, err)
	_, err = retry.conn.CallExtension(ctx, legionacp.MethodRewind, rewindRequest(sid, "after:2", ended))
	requireForkRefusal(t, err, -32602, "session_ended", "")
	after, err := r.log.Head(r.ctx, sid)
	if err != nil || after.HeadSeq != ended {
		t.Fatalf("closed session advanced beyond %d: %d, %v", ended, after.HeadSeq, err)
	}
}

// Simulate a legacy or inconsistent log read without asking the current writer to commit an
// invalid end record.
type omitRefusedRewinds struct{ Log }

func (l omitRefusedRewinds) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	events, err := l.Log.Range(ctx, sid, from, to)
	for i := range events {
		if events[i].Kind == event.KindSessionEnded {
			events[i].Body = json.RawMessage(`{"code":"closed"}`)
		}
	}
	return events, err
}

func TestRewindEndedWithoutOutcome(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(_ *rig, l Log) Log {
		return omitRefusedRewinds{Log: l}
	})
	c := r.dialStdio()
	airClient(c)
	sid := c.newSession()
	openForkSource(r, sid, 3)
	request, _, err := r.log.AppendInput(r.ctx, sid, event.Person(testOwner), mustEvent(t, event.KindRewindRequested, event.AuthorGateway,
		event.RewindRequested{HeadSeq: 3, ToSeq: 2}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	actor := event.Person(testOwner)
	if _, _, err := r.log.AppendInput(r.ctx, sid, actor, mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.write(sid, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, struct {
		event.SessionEnded
		RefusedRewinds []int64 `json:"refused_rewinds"`
	}{SessionEnded: event.SessionEnded{Code: event.CodeClosed}, RefusedRewinds: []int64{request}}))
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	_, err = c.conn.CallExtension(ctx, legionacp.MethodRewind, rewindRequest(sid, "after:2", 3))
	if ctx.Err() != nil {
		t.Fatal("rewind waiter reached the test deadline after session_ended without an outcome")
	}
	code, data := errorData(t, err)
	if code != -32603 || data.Code != "internal" || data.SessionID != sid.String() ||
		!strings.Contains(data.Detail, fmt.Sprintf("rewind request %d", request)) {
		t.Fatalf("unnamed rewind returned %v (%+v), want internal error for session %s and request %d", err, data, sid, request)
	}
}

func TestForkInheritsTheSourceToolBound(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initializePlain()
	source := c.newSession()
	advertised := []event.ToolSpec{
		{Name: "notes", Schema: json.RawMessage(`{}`)},
		{Name: "history", Schema: json.RawMessage(`{}`)},
	}
	r.write(source, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodOpen, WindowHead: &event.WindowHead{Tools: advertised},
		Definition: r.forkDefinitionMarker(),
	}))
	r.write(source, forkDocs(t, 1)...)
	fork := func(sid uuid.UUID, cursor string, keep []string) (uuid.UUID, error) {
		t.Helper()
		p := forkRequest(t, sid, cursor, "", true)
		if keep != nil {
			setForkMeta(t, &p.Meta, legionacp.KeyTools, keep)
		}
		resp, err := c.conn.UnstableForkSession(r.ctx, p)
		if err != nil {
			return uuid.Nil, err
		}
		return uuid.MustParse(string(resp.SessionId)), nil
	}
	assertBound := func(id uuid.UUID, where string, keep []string) {
		t.Helper()
		snap, err := r.log.Load(r.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := snap.Head.Spec.Fork.Keep; got == nil || !slices.Equal(got, keep) {
			t.Fatalf("fork %s regained tools: recorded keep %v (nil=%v), want %v", where, got, got == nil, keep)
		}
		cp, err := event.Decode[event.Checkpoint](snap.Checkpoint.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(cp.WindowHead.Tools, advertised, func(a, b event.ToolSpec) bool { return a.Name == b.Name }) {
			t.Fatalf("fork rewrote the advertised tool list: %v", cp.WindowHead.Tools)
		}
		if len(cp.AfterItems) == 0 {
			t.Fatal("nested fork did not carry a tool restriction marker")
		}
		allowed, ok := cp.AfterItems[len(cp.AfterItems)-1].AllowedTools()
		if !ok || !slices.Equal(allowed, keep) {
			t.Fatalf("fork %s opens with tools %v, want %v", where, allowed, keep)
		}
	}
	for _, keep := range [][]string{{"history"}, {}} {
		restricted, err := fork(source, "after:2", keep)
		if err != nil {
			t.Fatal(err)
		}
		// At event 2 the historical source window still declared both tools.
		for _, cursor := range []string{"after:3", "after:2"} {
			nested, err := fork(restricted, cursor, nil)
			if err != nil {
				t.Fatal(err)
			}
			assertBound(nested, "at "+cursor, keep)
		}
		narrowed, err := fork(restricted, "after:2", []string{"notes"})
		if err != nil {
			t.Fatal(err)
		}
		h, err := r.log.Head(r.ctx, narrowed)
		if err != nil || h.Spec.Fork == nil || h.Spec.Fork.Keep == nil || len(h.Spec.Fork.Keep) != 0 {
			t.Fatalf("asking for a withdrawn tool left authority %v, %v; want no tools", h.Spec.Fork, err)
		}
		// Exercise the persisted bound independently: the soft checkpoint has no marker,
		// and its advertised tools intentionally include names outside the bound.
		r.write(restricted, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
			Method: event.MethodSoft, CoversToSeq: 3, WindowHead: &event.WindowHead{Tools: advertised},
			WindowItems: []event.Item{forkText(event.RoleUser, "summary")},
		}))
		compacted, err := fork(restricted, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		assertBound(compacted, "after soft compaction", keep)
	}
	// An older cursor cannot restore a tool that the source's current window no longer offers.
	r.write(source, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: 2, WindowHead: &event.WindowHead{Tools: []event.ToolSpec{
			{Name: "history", Schema: json.RawMessage(`{}`)},
		}},
	}))
	older, err := fork(source, "after:2", []string{"notes", "history"})
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.log.Head(r.ctx, older)
	if err != nil || h.Spec.Fork == nil || !slices.Equal(h.Spec.Fork.Keep, []string{"history"}) {
		t.Fatalf("a historical cursor regained a tool missing from the current window: %v, %v", h.Spec.Fork, err)
	}
}

func TestCompactAnswersWithItsCommittedOutcome(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	owner, peer := r.dialTCP(), r.dialTCP()
	owner.initialize()
	peer.initialize()
	sid := owner.newSession()
	soft := legionacp.CompactParams{SessionID: sid.String(), Method: "soft", DeliveryID: "manual-soft"}
	shake := legionacp.CompactParams{SessionID: sid.String(), Method: "shake", DeliveryID: "manual-shake"}
	waitRequest := func(p legionacp.CompactParams) event.Event {
		t.Helper()
		in := r.waitEvent(sid, event.KindCompactRequested, func(ev event.Event) bool {
			req, err := event.Decode[event.CompactRequested](ev.Body)
			if err != nil {
				t.Fatal(err)
			}
			return req.DeliveryID == p.DeliveryID
		})
		req, _ := event.Decode[event.CompactRequested](in.Body)
		if string(req.Method) != p.Method {
			t.Fatalf("delivery %q committed method %q; want %q", p.DeliveryID, req.Method, p.Method)
		}
		return in
	}

	softAnswer := startTestCompaction(owner, soft)
	softRequest := waitRequest(soft)
	// The automatic checkpoint uses the same method as the manual request.
	r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, WindowItems: []event.Item{},
	}))
	_, err := peer.conn.CallExtension(peer.ctx, legionacp.MethodCompact, shake)
	requireRefusal(t, err, -32600, "compaction_busy", sid.String())

	softFailure := r.write(sid, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{
		RequestSeq: softRequest.Seq, Order: []event.Method{event.MethodSoft},
		Attempts: []event.Attempt{}, Reason: "the test driver refused soft compaction",
	}))[0]
	softAnswer(softFailure, event.KindCompactionFailed)

	shakeAnswer := startTestCompaction(peer, shake)
	shakeRequest := waitRequest(shake)
	r.write(sid, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{
		Order: []event.Method{event.MethodShake}, Attempts: []event.Attempt{}, Reason: "automatic compaction failed",
	}))
	// A replacement driver can finish a manual request written under an earlier lease.
	if err := r.log.Release(r.ctx, sid, r.epochs[sid]); err != nil {
		t.Fatal(err)
	}
	replacement, err := r.log.Acquire(r.ctx, sid, "replacement-driver")
	if err != nil {
		t.Fatal(err)
	}
	seqs, err := r.log.Write(r.ctx, sid, replacement, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		RequestSeq: shakeRequest.Seq, Method: event.MethodShake, WindowItems: []event.Item{},
	}))
	if err != nil {
		t.Fatal(err)
	}
	shakeCheckpoint := seqs[0]
	shakeAnswer(shakeCheckpoint, event.KindCheckpoint)

	// A retry can come from another connection and must still find its own result,
	// even after another request completed and the session was set aside.
	if err := r.log.Release(r.ctx, sid, replacement); err != nil {
		t.Fatal(err)
	}
	const why = "a later driver could not replay the session"
	for i := range 3 {
		epoch, err := r.log.Acquire(r.ctx, sid, "test-driver")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.log.RecordSessionFault(r.ctx, sid, epoch, shakeCheckpoint, shakeCheckpoint, false, why); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := r.log.Release(r.ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	if head, err := r.log.Head(r.ctx, sid); err != nil || head.QuarantineReason != why {
		t.Fatalf("session was not set aside: head=%+v error=%v", head, err)
	}
	startTestCompaction(peer, soft)(softFailure, event.KindCompactionFailed)
	startTestCompaction(owner, shake)(shakeCheckpoint, event.KindCheckpoint)

	evs, err := r.log.Range(r.ctx, sid, 1, shakeCheckpoint+2)
	if err != nil {
		t.Fatal(err)
	}
	var requests []int64
	for _, ev := range evs {
		if ev.Kind == event.KindCompactRequested {
			requests = append(requests, ev.Seq)
		}
	}
	if !slices.Equal(requests, []int64{softRequest.Seq, shakeRequest.Seq}) {
		t.Fatalf("compaction requests committed at %v; want only %d and %d", requests, softRequest.Seq, shakeRequest.Seq)
	}
}

func startTestCompaction(c *client, p legionacp.CompactParams) func(int64, event.Kind) {
	c.t.Helper()
	type answer struct {
		raw json.RawMessage
		err error
	}
	replies := make(chan answer, 1)
	go func() {
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodCompact, p)
		replies <- answer{raw, err}
	}()
	return func(seq int64, kind event.Kind) {
		c.t.Helper()
		select {
		case a := <-replies:
			var got legionacp.CompactResult
			if a.err != nil {
				c.t.Fatalf("compact delivery %q failed: %v", p.DeliveryID, a.err)
			}
			if err := json.Unmarshal(a.raw, &got); err != nil || got.Seq != seq || got.Kind != string(kind) {
				c.t.Fatalf("compact returned the wrong outcome for delivery %q: got %s (%v), want %s at seq %d", p.DeliveryID, a.raw, err, kind, seq)
			}
		case <-c.ctx.Done():
			c.t.Fatalf("compact delivery %q did not answer after its outcome committed", p.DeliveryID)
		}
	}
}

func commitTestCompactionFailure(r *rig, c *client, sid uuid.UUID, p legionacp.CompactParams) (event.Event, int64) {
	r.t.Helper()
	answer := startTestCompaction(c, p)
	in := r.waitEvent(sid, event.KindCompactRequested, nil)
	open := mustEvent(r.t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodOpen, WindowItems: []event.Item{},
	})
	failed := mustEvent(r.t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{
		RequestSeq: in.Seq, Order: []event.Method{event.MethodSoft},
		Attempts: []event.Attempt{}, Reason: "the test driver refused compaction",
	})
	seq := r.write(sid, open, failed)[1]
	answer(seq, event.KindCompactionFailed)
	return in, seq
}

func TestClientCannotSubmitAnInternalFrameURI(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialTCP()
	c.initialize()
	sid := c.newSession()
	wireID := acp.SessionId(sid.String())
	uri := "legion-frame:" + uuid.NewString() + ":7:0"
	validURI := "https://example.org/assets/legion-frame:thumbnail.png"
	uriOnly := acp.ImageBlock("", "image/png")
	uriOnly.Image.Uri = &validURI
	png := pngWithRows(t, 1, 1, 1, []byte{0, 0, 0, 0, 0}, 1)
	withData := acp.ImageBlock(png, "image/png")
	withData.Image.Uri = &uri
	for _, row := range []struct {
		name   string
		block  acp.ContentBlock
		code   string
		detail string
	}{
		{"image_uri_only", uriOnly, legionacp.ErrInvalidParams, "images must include inline base64 data"},
		{"image_with_internal_uri_and_inline_data", withData, legionacp.ErrInternalFrameURI, ""},
		{"resource_link", acp.ResourceLinkBlock("frame", "LEGION-FRAME:"+uuid.NewString()+":7:0"), legionacp.ErrInternalFrameURI, ""},
	} {
		for _, surface := range []string{"prompt", "submit"} {
			t.Run(surface+"/"+row.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
				defer cancel()
				blocks := []acp.ContentBlock{row.block}
				var err error
				if surface == "prompt" {
					_, err = c.conn.Prompt(ctx, acp.PromptRequest{SessionId: wireID, Prompt: blocks})
				} else {
					_, err = c.conn.CallExtension(ctx, legionacp.MethodSubmit, legionacp.SubmitParams{SessionID: sid.String(), Prompt: blocks})
				}
				requireRefusal(t, err, -32602, row.code, "")
				_, data := errorData(t, err)
				if !strings.Contains(data.Detail, row.detail) {
					t.Errorf("detail = %q; want it to contain %q", data.Detail, row.detail)
				}
			})
		}
	}
	got, err := r.log.Range(r.ctx, sid, 1, 100)
	if err != nil || len(got) != 0 {
		t.Fatalf("refused frame URIs committed %d events (range error %v); want none", len(got), err)
	}
	quiet := false
	valid := acp.ImageBlock(png, "image/png")
	valid.Image.Uri = &validURI
	actorExtension[legionacp.SubmitResult](c, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: sid.String(), Prompt: []acp.ContentBlock{valid}, Wake: &quiet,
	})
	got, err = r.log.Range(r.ctx, sid, 1, 100)
	if err != nil || len(got) != 1 {
		t.Fatalf("ordinary inline image committed %d events (%v); want one", len(got), err)
	}
	in, err := event.Decode[event.Input](got[0].Body)
	if err != nil || len(in.Items) != 1 || len(in.Items[0].Content) != 1 ||
		in.Items[0].Content[0].ImageURL != "data:image/png;base64,"+png {
		t.Fatalf("ordinary inline image changed in the log: %+v (%v)", in, err)
	}
}

func TestBurstOfLiveDeltasDoesNotFillThePeerNotificationQueue(t *testing.T) {
	s := newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1, event.Actor{}, uuid.Nil)
	const pieces = 1025 // The ACP SDK admits 1024 notifications before disconnecting.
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
	s := newStream(newConn(t.Context(), nil, nil, event.Actor{}), uuid.Nil, 1, event.Actor{}, uuid.Nil)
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
		s := &stream{c: c, sid: uuid.New(), lived: make(chan struct{}, 1), streamed: map[step]int64{}}
		go s.pump()
		before := time.Now()
		s.offerLive(live{turn: 1, step: 1, text: "first π", first: true})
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
	// Each of these fits its session's budget. The writer has already taken
	// the batches, so testing only the offer queue would miss this backlog.
	for range 18 {
		s := newStream(slow, uuid.New(), 1, event.Actor{}, uuid.Nil)
		s.offerLive(live{turn: 1, step: 1, text: text})
		if len(s.takeLive()) != 1 || slow.ctx.Err() != nil {
			t.Fatal("the connection exceeded its budget too early")
		}
	}
	s := newStream(slow, uuid.New(), 1, event.Actor{}, uuid.Nil)
	s.offerLive(live{turn: 1, step: 1, text: text})
	cause := context.Cause(slow.ctx)
	if cause == nil || !strings.Contains(cause.Error(), "16 MiB") || len(s.takeLive()) != 0 {
		t.Fatalf("the congested connection stayed open or queued past its 16 MiB limit: %v", cause)
	}
	s = newStream(other, uuid.New(), 1, event.Actor{}, uuid.Nil)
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

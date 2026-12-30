package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

var (
	_ acp.Client                 = (*Conn)(nil)
	_ acp.ExtensionMethodHandler = (*Conn)(nil)
)

// resumeAndLoad offers both ways to reopen a session.
var resumeAndLoad = acp.AgentCapabilities{
	LoadSession:         true,
	SessionCapabilities: acp.SessionCapabilities{Resume: &acp.SessionResumeCapabilities{}},
}

// Rule 1. After a lost connection the caller connects again and calls Resume or Load. A failure of
// either is an error. It never becomes the other call or a new session.
func TestRule1ReopenNeverBecomesAnythingElse(t *testing.T) {
	t.Parallel()

	t.Run("a lost connection ends the client, and a new one reopens the session", func(t *testing.T) {
		t.Parallel()
		h := newRecorder()
		a, clientEnd := startAgent(t, resumeAndLoad, nil)
		ctx := t.Context()
		c, err := Connect(ctx, clientEnd, Options{Handler: h})
		if err != nil {
			t.Fatalf("Connect = %v", err)
		}
		_ = a.conn.Close()
		select {
		case <-c.Done():
		case <-time.After(wait):
			t.Fatalf("Done did not close within %s of the agent's exit", wait)
		}
		if c.Err() == nil {
			t.Error("Err = nil after the connection was lost, want a cause")
		}

		second, againsAgent := startAgent(t, resumeAndLoad, nil)
		_ = second
		c2, err := Connect(ctx, againsAgent, Options{Handler: newRecorder()})
		if err != nil {
			t.Fatalf("the second Connect = %v", err)
		}
		defer c2.Close()

		done := make(chan error, 1)
		go func() {
			_, err := c2.Resume(ctx, "ses-1", ReopenRequest{Cwd: "/w"})
			done <- err
		}()
		m := second.next(acp.AgentMethodSessionResume)
		second.reply(m.ID, acp.ResumeSessionResponse{})
		if err := <-done; err != nil {
			t.Fatalf("Resume = %v", err)
		}
		if second.sent(acp.AgentMethodSessionNew) {
			t.Error("the client sent session/new, and a resume may never become one")
		}
	})

	t.Run("a refused resume is an error and sends nothing else", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		done := make(chan error, 1)
		go func() {
			_, err := c.Resume(t.Context(), "gone", ReopenRequest{Cwd: "/w"})
			done <- err
		}()
		m := a.next(acp.AgentMethodSessionResume)
		// The shape claude-agent-acp, codex-acp and Oh My Pi all answer. The code is written
		// out, because the agent's wire is what this holds the package to, not its own constant.
		a.replyError(m.ID, -32002, "Session not found: gone", `{"sessionId":"gone"}`)

		err := <-done
		if !errors.Is(err, ErrNoSession) {
			t.Fatalf("Resume of a session the agent does not hold = %v, want ErrNoSession", err)
		}
		var re *acp.RequestError
		if !errors.As(err, &re) || re.Code != -32002 {
			t.Fatalf("the agent's own answer did not survive: %v", err)
		}
		a.quiet(200 * time.Millisecond)
		for _, method := range []string{acp.AgentMethodSessionLoad, acp.AgentMethodSessionNew} {
			if a.sent(method) {
				t.Errorf("a failed resume sent %s", method)
			}
		}
	})

	t.Run("pi-acp states the reason in Data instead of the code", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		done := make(chan error, 1)
		go func() {
			_, err := c.Load(t.Context(), "gone", ReopenRequest{Cwd: "/w"})
			done <- err
		}()
		m := a.next(acp.AgentMethodSessionLoad)
		a.replyError(m.ID, -32602, "Invalid params", `{"errorKind":"unknown_session","message":"unknown session id"}`)
		if err := <-done; !errors.Is(err, ErrNoSession) {
			t.Fatalf("Load = %v, want ErrNoSession", err)
		}
	})

	t.Run("an agent that does not offer the method is refused before anything is sent", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, acp.AgentCapabilities{}, nil, newRecorder())
		if _, err := c.Resume(t.Context(), "ses", ReopenRequest{Cwd: "/w"}); !errors.Is(err, ErrNotOffered) {
			t.Errorf("Resume with no resume capability = %v, want ErrNotOffered", err)
		}
		if _, err := c.Load(t.Context(), "ses", ReopenRequest{Cwd: "/w"}); !errors.Is(err, ErrNotOffered) {
			t.Errorf("Load with loadSession false = %v, want ErrNotOffered", err)
		}
		a.quiet(200 * time.Millisecond)
	})

	t.Run("a method-not-found answer is ErrNotOffered", func(t *testing.T) {
		t.Parallel()
		c, a := connect(t, resumeAndLoad, nil, newRecorder())
		done := make(chan error, 1)
		go func() {
			_, err := c.Resume(t.Context(), "ses", ReopenRequest{Cwd: "/w"})
			done <- err
		}()
		m := a.next(acp.AgentMethodSessionResume)
		// pi-acp 0.0.36 answered this to session/resume.
		a.replyError(m.ID, -32601, `"Method not found": session/resume`, `{"method":"session/resume"}`)
		if err := <-done; !errors.Is(err, ErrNotOffered) {
			t.Fatalf("Resume = %v, want ErrNotOffered", err)
		}
	})
}

// Rule 2. Steer that answers ErrIdle put nothing into the conversation, so the caller can send the
// same message with Prompt.
func TestRule2SteerIdleConsumesNothing(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	s := newSession(t, c, a, "ses-1", "")

	blocks := []acp.ContentBlock{acp.TextBlock("take this")}
	done := make(chan error, 1)
	go func() { done <- s.Steer(t.Context(), blocks, map[string]any{"mine": "kept"}) }()

	m := a.next(legionacp.MethodSteering)
	var params struct {
		SessionID string   `json:"sessionId"`
		Prompt    []any    `json:"prompt"`
		Meta      acp.Meta `json:"_meta"`
	}
	if err := json.Unmarshal(m.Params, &params); err != nil {
		t.Fatalf("the steering params: %v", err)
	}
	var steering legionacp.SteeringMeta
	if err := params.Meta.Get(legionacp.SteeringKey, &steering); err != nil || steering.IdleBehavior != legionacp.IdlePromptRequired {
		t.Fatalf("the steer asked for %+v (%v), want idleBehavior %s, or an idle agent starts a turn of its own",
			steering, err, legionacp.IdlePromptRequired)
	}
	if _, ok := params.Meta["mine"]; !ok {
		t.Error("the caller's own _meta did not reach the agent")
	}

	a.reply(m.ID, legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonNoRunningTurn})
	if err := <-done; !errors.Is(err, ErrIdle) {
		t.Fatalf("Steer with no turn running = %v, want ErrIdle", err)
	}

	// The caller now sends the same blocks as a prompt, which is what ErrIdle is for.
	promptDone := make(chan error, 1)
	go func() {
		_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: blocks})
		promptDone <- err
	}()
	p := a.next(acp.AgentMethodSessionPrompt)
	a.reply(p.ID, acp.PromptResponse{StopReason: acp.StopReasonEndTurn})
	if err := <-promptDone; err != nil {
		t.Fatalf("Prompt after ErrIdle = %v", err)
	}
}

func TestSteerWithoutTheConvention(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	if err := s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("x")}, nil); !errors.Is(err, ErrNoSteering) {
		t.Fatalf("Steer on an agent that does not offer it = %v, want ErrNoSteering", err)
	}
	a.quiet(200 * time.Millisecond)
}

func TestSteerRefusedAsAnUnknownMethod(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() { done <- s.Steer(t.Context(), []acp.ContentBlock{acp.TextBlock("x")}, nil) }()
	m := a.next(legionacp.MethodSteering)
	a.replyError(m.ID, -32601, "Method not found", `{"method":"_session/steering"}`)
	if err := <-done; !errors.Is(err, ErrNoSteering) {
		t.Fatalf("Steer = %v, want ErrNoSteering", err)
	}
}

// Rule 3. The package never says which turn an update belongs to. Updates outside a turn and
// updates of several sessions can overlap a Prompt. Each reaches the handler with its session ID.
func TestRule3UpdatesOfSeveralSessionsOverlapAPrompt(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	c, a := connect(t, resumeAndLoad, nil, h)
	first := newSession(t, c, a, "ses-1", "")
	second := newSession(t, c, a, "ses-2", "")

	done := make(chan error, 1)
	go func() {
		_, err := first.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	m := a.next(acp.AgentMethodSessionPrompt)

	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"one"}}}`)
	a.update(`{"sessionId":"ses-2","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"two"}}}`)
	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"three"}}}`)
	a.reply(m.ID, acp.PromptResponse{StopReason: acp.StopReasonEndTurn})

	if err := <-done; err != nil {
		t.Fatalf("Prompt = %v", err)
	}
	got := h.all()
	if len(got) != 3 {
		t.Fatalf("the handler had %d updates when Prompt returned, want the 3 that came before the answer", len(got))
	}
	for i, want := range []acp.SessionId{"ses-1", "ses-2", "ses-1"} {
		if got[i].SessionID != want {
			t.Errorf("update %d is of session %q, want %q", i, got[i].SessionID, want)
		}
	}
	if second.ID() != "ses-2" {
		t.Errorf("the second session's ID = %q", second.ID())
	}
}

// Rule 4. A cancelled ctx on Prompt stops the wait. It does not stop the turn. Cancel does.
func TestRule4CancelledContextDoesNotStopTheTurn(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	c, a := connect(t, resumeAndLoad, nil, h)
	s := newSession(t, c, a, "ses-1", "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := s.Prompt(ctx, acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	m := a.next(acp.AgentMethodSessionPrompt)

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Prompt on a cancelled ctx = %v, want context.Canceled", err)
		}
	case <-time.After(wait):
		t.Fatalf("Prompt did not return within %s of its ctx being cancelled", wait)
	}

	// The turn runs on: nothing told the agent to stop it.
	a.quiet(300 * time.Millisecond)
	if a.sent("$/cancel_request") {
		t.Error("the client sent $/cancel_request, which an agent may read as a stop of the turn")
	}
	if a.sent(acp.AgentMethodSessionCancel) {
		t.Error("the client sent session/cancel, and only Cancel may do that")
	}

	// Cancel does stop it.
	if err := s.Cancel(t.Context()); err != nil {
		t.Fatalf("Cancel = %v", err)
	}
	stop := a.next(acp.AgentMethodSessionCancel)
	if stop.ID != nil {
		t.Error("session/cancel was sent as a request; ACP states it as a notification")
	}
	a.reply(m.ID, acp.PromptResponse{StopReason: acp.StopReasonCancelled})
}

func TestRule4CancelledContextOfASteerTellsTheAgentNothing(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, steeringMeta(t), newRecorder())
	s := newSession(t, c, a, "ses-1", "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Steer(ctx, []acp.ContentBlock{acp.TextBlock("take this")}, nil) }()
	m := a.next(legionacp.MethodSteering)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Steer on a cancelled ctx = %v, want context.Canceled", err)
		}
	case <-time.After(wait):
		t.Fatalf("Steer did not return within %s of its ctx being cancelled", wait)
	}
	a.quiet(300 * time.Millisecond)
	if a.sent("$/cancel_request") {
		t.Error("the client sent $/cancel_request, which an agent may read as a stop of the turn")
	}
	a.reply(m.ID, legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected})
}

// Rule 5. An answer arrives while the handler is blocked on an update.
func TestRule5AnAnswerArrivesWhileTheHandlerIsBlocked(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)

	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"one"}}}`)
	select {
	case <-h.entered:
	case <-time.After(wait):
		t.Fatalf("the handler did not get the update within %s", wait)
	}

	answered := make(chan error, 1)
	go func() {
		_, err := c.Call(t.Context(), legionacp.MethodState, legionacp.SessionParams{SessionID: "ses-1"})
		answered <- err
	}()
	m := a.next(legionacp.MethodState)
	a.reply(m.ID, legionacp.StateResult{SessionID: "ses-1", State: "idle"})

	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("Call = %v", err)
		}
	case <-time.After(wait):
		t.Fatalf("the answer waited for the blocked handler for %s; a slow handler must hold back no answer", wait)
	}
	h.release()
}

// Rule 6. An unknown field in Data or _meta reaches the caller unchanged.
func TestRule6UnknownFieldsReachTheCallerUnchanged(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())

	const meta = `{"vendor.example/thing":{"deep":[1,{"on":true}]},"count":9007199254740993}`
	s := newSession(t, c, a, "ses-1", meta)

	got := s.Meta()
	thing, ok := got["vendor.example/thing"]
	if !ok {
		t.Fatalf("Meta lost the agent's own key: %+v", got)
	}
	again, err := json.Marshal(thing)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != `{"deep":[1,{"on":true}]}` {
		t.Errorf("Meta changed the value: %s", again)
	}
	number, ok := got["count"].(json.Number)
	if !ok || number.String() != "9007199254740993" {
		t.Errorf("Meta turned a large integer into %#v; every digit must survive", got["count"])
	}

	done := make(chan error, 1)
	go func() {
		_, err := c.Resume(t.Context(), "gone", ReopenRequest{Cwd: "/w"})
		done <- err
	}()
	m := a.next(acp.AgentMethodSessionResume)
	const data = `{"sessionId":"gone","vendor.example/why":{"tries":2},"big":9007199254740993}`
	a.replyError(m.ID, -32002, "Session not found: gone", data)

	err = <-done
	var re *acp.RequestError
	if !errors.As(err, &re) {
		t.Fatalf("the agent's answer did not survive as a RequestError: %v", err)
	}
	var compact map[string]json.RawMessage
	if err := json.Unmarshal(re.Data, &compact); err != nil {
		t.Fatalf("Data: %v", err)
	}
	if string(compact["vendor.example/why"]) != `{"tries":2}` || string(compact["big"]) != "9007199254740993" {
		t.Errorf("Data reached the caller as %s, want the agent's own bytes", re.Data)
	}
}

// Rule 7. An update of a kind that this SDK does not list reaches the handler, in its place in the
// order, with Typed nil.
func TestRule7AnUnlistedKindReachesTheHandler(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	_, a := connect(t, resumeAndLoad, nil, h)

	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"before"}}}`)
	// codex-acp 2.18.0 sends this on ACP version 1, and Codex's wake after a background command
	// rests on it.
	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"async_task_spawned","taskId":"t1","command":"make"},"_meta":{"codex":{"n":1}}}`)
	a.update(`{"sessionId":"ses-2","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"after"}}}`)
	h.awaitUpdates(t, 3)

	got := h.all()
	kinds := []string{"agent_message_chunk", "async_task_spawned", "agent_message_chunk"}
	sessions := []acp.SessionId{"ses-1", "ses-1", "ses-2"}
	for i := range kinds {
		if got[i].Kind != kinds[i] || got[i].SessionID != sessions[i] {
			t.Fatalf("update %d is %q of %q, want %q of %q", i, got[i].Kind, got[i].SessionID, kinds[i], sessions[i])
		}
	}
	if got[0].Typed == nil || got[0].Fault != FaultNone {
		t.Errorf("a listed kind came through as fault %s", got[0].Fault)
	}
	if got[2].Typed == nil || got[2].Fault != FaultNone {
		t.Errorf("the listed kind after the unlisted one came through as fault %s", got[2].Fault)
	}
	if got[1].Typed != nil {
		t.Error("an unlisted kind came through with a typed value, which this SDK cannot build")
	}
	if got[1].Fault != FaultKind {
		t.Errorf("an unlisted kind came through as fault %s, want %s", got[1].Fault, FaultKind)
	}
	if got[1].Err == nil {
		t.Error("an unlisted kind came through with no decoder answer behind its fault")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(got[1].Raw, &raw); err != nil {
		t.Fatalf("Raw of the unlisted kind: %v", err)
	}
	if string(raw["_meta"]) != `{"codex":{"n":1}}` {
		t.Errorf("Raw lost the agent's _meta: %s", got[1].Raw)
	}
	if !strings.Contains(string(raw["update"]), `"command":"make"`) {
		t.Errorf("Raw lost the update's own fields: %s", raw["update"])
	}
}

// The control for rule 7: the SDK's own path loses the same update, so the check above can fail.
func TestControlTheSDKLosesAnUnlistedKind(t *testing.T) {
	t.Parallel()
	clientEnd, agentEnd := net.Pipe()
	defer clientEnd.Close()
	defer agentEnd.Close()

	seen := make(chan acp.SessionNotification, 4)
	plain := &sdkOnlyClient{seen: seen}
	acp.NewClientSideConnection(plain, clientEnd, clientEnd)

	line := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"async_task_spawned","taskId":"t1"}}}`
	if _, err := fmt.Fprintf(agentEnd, "%s\n", line); err != nil {
		t.Fatal(err)
	}
	// A listed kind after it, to prove the reader is alive and the check can see an update at all.
	known := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"x"}}}}`
	if _, err := fmt.Fprintf(agentEnd, "%s\n", known); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-seen:
		if got.Update.AgentMessageChunk == nil {
			t.Fatalf("the SDK gave the plain client %+v first; the control proves nothing", got.Update)
		}
	case <-time.After(wait):
		t.Fatalf("the SDK gave the plain client no update within %s, so this control cannot see one", wait)
	}
	select {
	case got := <-seen:
		t.Fatalf("the SDK gave the plain client a second update (%+v); it was supposed to lose the unlisted kind", got.Update)
	default:
	}
}

type sdkOnlyClient struct {
	seen chan acp.SessionNotification
}

func (s *sdkOnlyClient) SessionUpdate(_ context.Context, p acp.SessionNotification) error {
	s.seen <- p
	return nil
}

func (s *sdkOnlyClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (s *sdkOnlyClient) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound("x")
}

func (s *sdkOnlyClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound("x")
}

// A caller tells an unreadable envelope, a listed kind with content the SDK refuses, and a kind it
// does not list apart.
func TestTheThreeFaults(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	_, a := connect(t, resumeAndLoad, nil, h)

	a.update(`"not an object"`)
	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"tool_call","toolCallId":7}}`)
	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"async_task_state_update","taskId":"t1"}}`)
	h.awaitUpdates(t, 3)

	got := h.all()
	for i, want := range []Fault{FaultEnvelope, FaultContent, FaultKind} {
		if got[i].Fault != want {
			t.Errorf("update %d has fault %s, want %s (err %v, raw %s)", i, got[i].Fault, want, got[i].Err, got[i].Raw)
		}
		if got[i].Typed != nil {
			t.Errorf("update %d has a typed value with fault %s", i, got[i].Fault)
		}
		if got[i].Err == nil {
			t.Errorf("update %d has fault %s and no error behind it", i, got[i].Fault)
		}
	}
	if got[1].Kind != "tool_call" || got[2].Kind != "async_task_state_update" {
		t.Errorf("the kinds read back as %q and %q", got[1].Kind, got[2].Kind)
	}
}

// A queued update keeps its own bytes, and the reader's buffer is used again under it.
func TestQueuedUpdatesKeepTheirOwnBytes(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	_, a := connect(t, resumeAndLoad, nil, h)

	a.update(`{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"first"}}}`)
	select {
	case <-h.entered:
	case <-time.After(wait):
		t.Fatalf("the handler did not get the first update within %s", wait)
	}
	filler := strings.Repeat("y", 200000)
	for range 4 {
		a.update(fmt.Sprintf(`{"sessionId":"ses-2","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`, filler))
	}
	h.release()
	h.awaitUpdates(t, 5)

	got := h.all()
	if !strings.Contains(string(got[0].Raw), `"first"`) {
		t.Errorf("the first update's bytes were written over: %.120s", got[0].Raw)
	}
	if got[0].Typed == nil || got[0].Typed.Update.AgentMessageChunk == nil {
		t.Fatalf("the first update lost its typed value")
	}
}

func TestAnAgentThatIsFasterThanTheHandlerWaits(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	const all = backlogSize + 5000
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		var lines strings.Builder
		for i := range all {
			fmt.Fprintf(&lines, `{"jsonrpc":"2.0","method":"session/update","params":`+chunk+"}\n", fmt.Sprint(i))
		}
		_, _ = a.conn.Write([]byte(lines.String()))
	}()
	fill(t, c)
	h.release()
	h.awaitUpdates(t, all)
	<-wrote
	for i, u := range h.all() {
		if want := fmt.Sprintf(`"text":"%d"`, i); !strings.Contains(string(u.Raw), want) {
			t.Fatalf("update %d is %s, want %s", i, u.Raw, want)
		}
	}
	if err := c.Err(); err != nil {
		t.Fatalf("the connection ended with %v", err)
	}
}

type saysAtTheEnd struct {
	net.Conn
	last io.Reader
}

func (s saysAtTheEnd) Read(p []byte) (int, error) {
	if n, err := s.Conn.Read(p); err == nil {
		return n, nil
	}
	return s.last.Read(p)
}

func TestWhatWasReadBeforeCloseComes(t *testing.T) {
	t.Parallel()
	var last strings.Builder
	for i := range 200 {
		fmt.Fprintf(&last, `{"jsonrpc":"2.0","method":"session/update","params":`+chunk+"}\n", fmt.Sprint(i))
	}
	_, clientEnd := startAgent(t, resumeAndLoad, nil)
	h := newRecorder()
	c, err := Connect(t.Context(), saysAtTheEnd{clientEnd, strings.NewReader(last.String())}, Options{Handler: h})
	if err != nil {
		t.Fatalf("Connect = %v", err)
	}
	_ = c.Close()
	select {
	case <-c.Drained():
	case <-time.After(wait):
		t.Fatalf("the handler did not have the last updates within %s", wait)
	}
	if n := h.count(); n != 200 {
		t.Fatalf("the handler got %d of the 200 updates that were read when the connection closed", n)
	}
}

func TestTheAgentsLinesComeAlsoAfterAFailedWrite(t *testing.T) {
	t.Parallel()
	a, clientEnd := startAgent(t, resumeAndLoad, nil)
	rw := &brokenInput{Conn: clientEnd}
	h := newRecorder()
	h.holdAt(1)
	c, err := Connect(t.Context(), rw, Options{Handler: h})
	if err != nil {
		t.Fatalf("Connect = %v", err)
	}
	const all = backlogSize + 100
	go func() {
		defer func() { _ = a.conn.Close() }()
		for i := range all {
			if a.tryUpdate(fmt.Sprintf(chunk, fmt.Sprint(i))) != nil {
				return
			}
		}
	}()
	fill(t, c)
	rw.broken.Store(true)
	if err := c.Notify(t.Context(), "_x/y", nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Notify = %v, want the write's own cause", err)
	}
	h.release()
	select {
	case <-c.Drained():
	case <-time.After(wait):
		t.Fatalf("the handler did not have the last updates within %s", wait)
	}
	if n := h.count(); n != all {
		t.Fatalf("the handler got %d of the %d updates", n, all)
	}
}

func TestCloseEndsAConnectionWhoseHandlerIsStuck(t *testing.T) {
	t.Parallel()
	h := newRecorder()
	h.holdAt(1)
	c, a := connect(t, resumeAndLoad, nil, h)
	defer h.release()
	go func() {
		for i := range backlogSize + 8 {
			if a.tryUpdate(fmt.Sprintf(chunk, fmt.Sprint(i))) != nil {
				return
			}
		}
	}()
	fill(t, c)
	_ = c.Close()
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatalf("the connection did not end within %s of Close", wait)
	}
}

func fill(t *testing.T, c *Conn) {
	t.Helper()
	for end := time.Now().Add(wait); len(c.queue) < cap(c.queue); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the queue holds %d after %s, want it full", len(c.queue), wait)
		}
	}
}

// A prompt the agent refuses because a turn runs is ErrBusy, in each shape an agent is seen to
// send.
func TestPromptBusy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code int
		data string
	}{
		{"Oh My Pi's ACP mode", -32003, `{"reason":"session_busy","hint":"steer|followUp|wait"}`},
		{"pi-acp", -32602, `{"errorKind":"session_busy","message":"session has a turn in flight"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, resumeAndLoad, nil, newRecorder())
			s := newSession(t, c, a, "ses-1", "")
			done := make(chan error, 1)
			go func() {
				_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
				done <- err
			}()
			m := a.next(acp.AgentMethodSessionPrompt)
			a.replyError(m.ID, tc.code, "Agent is already processing.", tc.data)

			err := <-done
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("Prompt = %v, want ErrBusy", err)
			}
			var re *acp.RequestError
			if !errors.As(err, &re) || re.Code != tc.code {
				t.Fatalf("ErrBusy did not keep the agent's own answer: %v", err)
			}
		})
	}
}

// A refusal that is not about a running turn stays as the agent answered it.
func TestControlAnotherRefusalIsNotBusy(t *testing.T) {
	t.Parallel()
	c, a := connect(t, resumeAndLoad, nil, newRecorder())
	s := newSession(t, c, a, "ses-1", "")
	done := make(chan error, 1)
	go func() {
		_, err := s.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	m := a.next(acp.AgentMethodSessionPrompt)
	a.replyError(m.ID, -32602, "Invalid params", `{"errorKind":"empty_prompt"}`)
	if err := <-done; errors.Is(err, ErrBusy) {
		t.Fatalf("a refusal for an empty prompt read as ErrBusy: %v", err)
	}
}

// Connect refuses an agent that speaks another protocol version.
func TestConnectRefusesAnotherProtocolVersion(t *testing.T) {
	t.Parallel()
	clientEnd, agentEnd := net.Pipe()
	defer agentEnd.Close()
	go func() {
		scanner := newLineScanner(agentEnd)
		for scanner.Scan() {
			var m message
			if json.Unmarshal(scanner.Bytes(), &m) != nil || m.ID == nil {
				continue
			}
			fmt.Fprintf(agentEnd, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":2,"authMethods":[]}}`+"\n", string(*m.ID))
		}
	}()
	if _, err := Connect(t.Context(), clientEnd, Options{Handler: newRecorder()}); err == nil {
		t.Fatal("Connect took an agent that answered ACP version 2; this package speaks version 1")
	}
}

// Connect refuses a nil handler, and does not leave it to fail at the agent's first update. The
// agent answers here, so a Connect that goes on succeeds.
func TestConnectRefusesANilHandler(t *testing.T) {
	t.Parallel()
	_, clientEnd := startAgent(t, resumeAndLoad, nil)
	defer clientEnd.Close()
	if _, err := Connect(t.Context(), clientEnd, Options{}); err == nil {
		t.Fatal("Connect took no Handler")
	}
}

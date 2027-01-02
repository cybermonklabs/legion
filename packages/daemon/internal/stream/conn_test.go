package stream

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func agentEndFrame(t *testing.T, size int) []byte {
	t.Helper()
	head := `{"type":"agent_end","messages":[{"role":"user","content":"`
	tail := `"}]}`
	return []byte(head + strings.Repeat("x", size-len(head)-len(tail)) + tail)
}

func (p *peer) sendChunked(chunkID string, frame []byte) {
	p.t.Helper()
	chunks, err := shimwire.SplitChunks(chunkID, frame)
	if err != nil {
		p.t.Fatalf("SplitChunks: %v", err)
	}
	for _, chunk := range chunks {
		p.send(chunk)
	}
}

func (h *harness) prompt(p *peer, deliveryID, message string) (shimwire.Prompt, <-chan error) {
	h.t.Helper()
	conn := h.conn()
	result := async(func() error { return conn.Prompt(context.Background(), runtime.NewSend(deliveryID), message) })
	p.negotiate()
	return p.expect(shimwire.TypePrompt).(shimwire.Prompt), result
}

func TestPromptReturnsNilOnTheAck(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	send := runtime.NewSend("delivery-1")
	result := async(func() error { return conn.Prompt(context.Background(), send, "verify <#41> & report") })
	p.negotiate()
	frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	if frame.DeliveryID != send.Delivery || frame.Message != "verify <#41> & report" || frame.ID != send.ID {
		t.Fatalf("prompt frame = %#v, want send %#v and the message", frame, send)
	}
	select {
	case err := <-result:
		t.Fatalf("Prompt returned before the ack: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt = %v, want nil on the ack", err)
	}
}

func TestPromptReturnsATypedRefusal(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
	err := awaitResult(t, result)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Command != shimwire.TypePrompt || refused.Reason != "Agent is busy" {
		t.Fatalf("Prompt = %v, want a RefusedError for prompt carrying %q", err, "Agent is busy")
	}
	if isClosed(err) {
		t.Fatal("a refusal reads as a transport failure")
	}
}

func TestPromptReturnsATransportErrorWhenTheConnectionClosesFirst(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	_, result := h.prompt(p, "delivery-1", "verify #41")
	p.conn.Close()
	err := awaitResult(t, result)
	var refused *RefusedError
	if !isClosed(err) || errors.As(err, &refused) {
		t.Fatalf("Prompt = %v, want ErrClosed", err)
	}
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	if err := conn.Prompt(context.Background(), runtime.NewSend("delivery-2"), "again"); !isClosed(err) {
		t.Fatalf("Prompt on a closed connection = %v, want ErrClosed", err)
	}
}

func TestPromptHonoursItsContextAndTheRPCTimeout(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	ctx, cancel := context.WithCancel(context.Background())
	result := async(func() error { return conn.Prompt(ctx, runtime.NewSend("delivery-1"), "verify #41") })
	p.negotiate()
	p.expect(shimwire.TypePrompt)
	cancel()
	if err := awaitResult(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("Prompt after its context was cancelled = %v, want context.Canceled", err)
	}

	short := startListener(t, harnessOptions{rpcTimeout: 50 * time.Millisecond})
	q := dial(t, short.listener.Addr())
	q.hello(testToken)
	q.expect(shimwire.TypeHelloAck)
	short.next()
	quiet := short.conn()
	err := awaitResult(t, async(func() error { return quiet.Prompt(context.Background(), runtime.NewSend("delivery-1"), "verify #41") }))
	if !errors.Is(err, runtime.ErrNoAnswer) || errors.Is(err, runtime.ErrPromptUnanswered) {
		t.Fatalf("Prompt whose negotiation got no answer = %v, want runtime.ErrNoAnswer and not runtime.ErrPromptUnanswered: no prompt was written", err)
	}
}

func TestEachRefusalIsOnlyTheSentinelOfTheCommandItRefused(t *testing.T) {
	sentinels := []struct {
		name string
		err  error
	}{
		{"runtime.ErrPromptRefused", runtime.ErrPromptRefused},
		{"runtime.ErrTokenRefused", runtime.ErrTokenRefused},
	}
	const unreadToken = "agent-secrets: read the projected token /var/run/token: no such file or directory"
	var refusal *RefusedError
	for _, test := range []struct {
		name       string
		rpcTimeout time.Duration
		drive      func(h *harness, p *peer) error
		isCase     func(error) bool
		sentinel   error
		reason     string
	}{
		{name: "OMP refuses the prompt", sentinel: runtime.ErrPromptRefused, reason: "Agent is busy",
			drive: func(h *harness, p *peer) error {
				frame, result := h.prompt(p, "delivery-1", "verify #41")
				p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool { return errors.As(err, &refusal) && refusal.Command == shimwire.TypePrompt },
		},
		{name: "the shim refuses the token request", sentinel: runtime.ErrTokenRefused, reason: unreadToken,
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error {
					_, err := conn.AgentSecretsToken(context.Background())
					return err
				})
				request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
				p.send(shimwire.AgentSecretsTokenResult{ID: request.ID, OK: false, Error: unreadToken})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.As(err, &refusal) && refusal.Command == shimwire.TypeAgentSecretsToken
			},
		},
		{name: "an older shim forwards the token request and OMP refuses the command it does not know",
			sentinel: runtime.ErrTokenRefused, reason: "Unknown command: agent-secrets-token",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error {
					_, err := conn.AgentSecretsToken(context.Background())
					return err
				})
				request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
				p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeAgentSecretsToken,
					Success: false, Error: "Unknown command: agent-secrets-token"})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.As(err, &refusal) && refusal.Command == shimwire.TypeAgentSecretsToken
			},
		},
		{name: "the connection closes before the ack",
			drive: func(h *harness, p *peer) error {
				_, result := h.prompt(p, "delivery-1", "verify #41")
				p.conn.Close()
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool { return errors.Is(err, ErrClosed) },
		},
		{name: "the connection closes under the token request",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error {
					_, err := conn.AgentSecretsToken(context.Background())
					return err
				})
				p.expect(shimwire.TypeAgentSecretsToken)
				p.conn.Close()
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool { return errors.Is(err, ErrClosed) },
		},
		{name: "no answer within the RPC timeout", rpcTimeout: 300 * time.Millisecond,
			drive: func(h *harness, p *peer) error {
				_, result := h.prompt(p, "delivery-1", "verify #41")
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.Is(err, runtime.ErrNoAnswer) && errors.Is(err, runtime.ErrPromptUnanswered)
			},
		},
		{name: "the caller's deadline",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
				defer cancel()
				result := async(func() error { return conn.Prompt(ctx, runtime.NewSend("delivery-1"), "verify #41") })
				p.negotiate()
				p.expect(shimwire.TypePrompt)
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.Is(err, context.DeadlineExceeded) && errors.Is(err, runtime.ErrPromptUnanswered)
			},
		},
		{name: "OMP refuses the negotiation ahead of the prompt",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error { return conn.Prompt(context.Background(), runtime.NewSend("delivery-1"), "verify #41") })
				request := p.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
				p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeNegotiateProtocol, Success: false, Error: "unsupported"})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.As(err, &refusal) && refusal.Command == shimwire.TypeNegotiateProtocol
			},
		},
		{name: "OMP refuses a get_state",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error { _, err := conn.GetState(context.Background()); return err })
				p.negotiate()
				request := p.expect(shimwire.TypeGetState).(shimwire.GetState)
				p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeGetState, Success: false, Error: "busy"})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool { return errors.As(err, &refusal) && refusal.Command == shimwire.TypeGetState },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: test.rpcTimeout})
			err := test.drive(h, h.connect(testToken))
			if !test.isCase(err) {
				t.Fatalf("the call returned %v, not the failure this case is about", err)
			}
			for _, sentinel := range sentinels {
				want := sentinel.err == test.sentinel
				if got := errors.Is(err, sentinel.err); got != want {
					t.Fatalf("errors.Is(%v, %s) = %v, want %v", err, sentinel.name, got, want)
				}
			}
			if test.reason != "" {
				if reason := runtime.RefusalReason(err); reason != test.reason {
					t.Fatalf("runtime.RefusalReason(%v) = %q, want the far side's words %q", err, reason, test.reason)
				}
			}
		})
	}
}

func TestPromptRefusesAnEmptyDeliveryID(t *testing.T) {
	h := startListener(t, harnessOptions{})
	h.connect(testToken)
	if err := h.conn().Prompt(context.Background(), runtime.NewSend(""), "verify #41"); err == nil {
		t.Fatal("Prompt sent a prompt with no delivery id, which the shim cannot dedupe")
	}
}

func TestEventsCarryTheTurnInWireOrderAndNoAck(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	conn := h.conn()
	p.send(shimwire.AgentStart{})
	p.send(shimwire.ToolExecutionStart{ToolCallID: "toolu_turn1_0", ToolName: "bash",
		Args: json.RawMessage(`{"command":"echo hi"}`), Intent: "Running the case's step"})
	p.send(shimwire.AgentEnd{})
	p.conn.Close()
	want := []Event{
		Hello{Claim: testClaim, Generation: testGeneration},
		TurnStart{Claim: testClaim},
		ToolStep{Claim: testClaim, Tool: "bash", CallID: "toolu_turn1_0",
			ArgsBytes: 21, ArgsHash: "1eab1ef18bb109ae", ConnSequence: conn.Sequence()},
		TurnEnd{Claim: testClaim, Generation: testGeneration},
		Closed{Claim: testClaim, Generation: testGeneration},
	}
	var got []Event
	for range want {
		got = append(got, h.next())
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

func TestAToolStepEventRecordsACallsEndAndAnUnmodelledFrameIsDropped(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	p.send(shimwire.ToolExecutionEnd{ToolCallID: "toolu_turn1_0", ToolName: "bash"})
	p.send(shimwire.Raw{Type: "message_update", JSON: json.RawMessage(`{"type":"message_update","content":"thinking"}`)})
	p.conn.Close()
	want := ToolStep{Claim: testClaim, Tool: "bash", CallID: "toolu_turn1_0", End: true, ConnSequence: conn.Sequence()}
	if got := h.next(); !reflect.DeepEqual(got, want) {
		t.Fatalf("event = %#v, want %#v", got, want)
	}
	if got := h.next(); got != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event after the unmodelled frame = %#v, want the close: that frame is no event", got)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

func TestAMessageEndNamesTheModelThatAnswered(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	sequence := h.conn().Sequence()
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"user","content":"implement the plan"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"<synthetic>"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":""}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"second-model"}}`)})
	p.conn.Close()
	want := Answered{Claim: testClaim, Provider: "second", Model: "second-model", Generation: testGeneration, ConnSequence: sequence}
	if got := h.next(); !reflect.DeepEqual(got, want) {
		t.Fatalf("event = %#v, want %#v: the user's and the synthetic message name no model that answered", got, want)
	}
	if got := h.next(); got != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event after the answer = %#v, want the close", got)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

func TestAMessageEndNamingAModelNoStoreTakesAnswersWithNoModel(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	sequence := h.conn().Sequence()
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"first","model":"first-model"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"secret\u0000model"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"secret\u0000provider","model":"second-model"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"second-model"}}`)})
	p.conn.Close()
	for _, want := range []Event{
		Answered{Claim: testClaim, Provider: "first", Model: "first-model", Generation: testGeneration, ConnSequence: sequence},
		Answered{Claim: testClaim, Generation: testGeneration, ConnSequence: sequence},
		Answered{Claim: testClaim, Generation: testGeneration, ConnSequence: sequence},
		Answered{Claim: testClaim, Provider: "second", Model: "second-model", Generation: testGeneration, ConnSequence: sequence},
		Closed{Claim: testClaim, Generation: testGeneration},
	} {
		if got := h.next(); !reflect.DeepEqual(got, want) {
			t.Fatalf("event = %#v, want %#v: a model or a provider holding U+0000 answers with no model", got, want)
		}
	}
	h.stop()
	var dropped []string
	for _, line := range h.logs.Lines() {
		if strings.Contains(line, "secret") {
			t.Errorf("a log line quotes the text a frame named: %q", line)
		}
		if strings.HasPrefix(line, "worker-stream: dropped the model a message_end named") {
			dropped = append(dropped, line)
		}
	}
	if len(dropped) != 2 || !strings.Contains(dropped[0], "claim="+string(testClaim)) || !strings.Contains(dropped[0], "field=message.model") ||
		!strings.Contains(dropped[1], "claim="+string(testClaim)) || !strings.Contains(dropped[1], "field=message.provider") {
		t.Fatalf("the lines naming the dropped models = %q, want one naming the claim and message.model, then one naming the claim and message.provider", dropped)
	}
}

func TestAWorkersExtensionErrorIsLogged(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	p.send(shimwire.Raw{Type: "extension_error", JSON: json.RawMessage(`{"type":"extension_error","extensionPath":"/opt/legion/pi-legion/dist/legion.js","event":"session_start","error":"LEGION_DAEMON_URL is required for Legion"}`)})
	p.conn.Close()
	for _, want := range []Event{Hello{Claim: testClaim, Generation: testGeneration}, Closed{Claim: testClaim, Generation: testGeneration}} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
	h.stop()
	logs := h.logs.Lines()
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "worker-stream: an extension of the worker's Oh My Pi failed") ||
		!strings.Contains(logs[0], "claim="+string(testClaim)) ||
		!strings.Contains(logs[0], "extension=/opt/legion/pi-legion/dist/legion.js") ||
		!strings.Contains(logs[0], "event=session_start") ||
		!strings.Contains(logs[0], "error=LEGION_DAEMON_URL is required for Legion") {
		t.Fatalf("logs = %q, want one warning naming the claim, the extension, its event and its error", logs)
	}
}

func TestTurnStartCarriesTheDeliveryIDOnlyWhenTheFrameDid(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	p.send(shimwire.AgentStart{DeliveryID: "delivery-1"})
	p.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: testClaim, DeliveryID: "delivery-1"}) {
		t.Fatalf("replayed start = %#v, want its delivery id", event)
	}
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("OMP's own start = %#v, want no delivery id", event)
	}
}

func TestAPromptResultNamesTheDeliveryItsRequestIDCarries(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	p.send(shimwire.AgentEnd{})
	p.send(shimwire.PromptResult{ID: "a-request-no-prompt-carried", AgentInvoked: true})
	p.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
	p.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "aborted"})
	p.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true})
	p.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: false, Error: &shimwire.PromptError{Message: "no model"}})
	want := []Event{
		TurnEnd{Claim: testClaim, Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, AgentInvoked: true, Status: "completed", Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, AgentInvoked: true, Status: "aborted", Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, AgentInvoked: true, Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, Error: "no model", Outcome: runtime.OutcomeNoTurnRun, Generation: testGeneration},
	}
	for _, want := range want {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
}

func TestATurnThatEndedInAProviderErrorStillReportsItsResult(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	first, result := h.prompt(p, "delivery-1", "implement the plan")
	p.send(shimwire.Response{ID: first.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	p.send(shimwire.AgentEnd{})
	p.writeRaw(`{"type":"prompt_result","id":"` + first.ID + `","agentInvoked":true,"status":"error",` +
		`"error":{"message":"429 Too Many Requests","provider":"anthropic","model":"claude-opus-4-5","httpStatus":429,"retryable":true},` +
		"\"sessionSettled\":true}\n")
	for _, want := range []Event{
		TurnEnd{Claim: testClaim, Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: first.ID, AgentInvoked: true, Status: "error", Error: "429 Too Many Requests",
			Retryable: true, HTTPStatus: 429, Provider: "anthropic", Model: "claude-opus-4-5", Generation: testGeneration},
	} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}

	next := async(func() error {
		return h.conn().Prompt(context.Background(), runtime.NewSend("delivery-2"), "test the change")
	})
	second := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	p.send(shimwire.Response{ID: second.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, next); err != nil {
		t.Fatalf("the delivery after the failed turn: %v", err)
	}
}

func TestAPromptResultCarriesTheTurnSequenceTheBridgeNames(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	first, result := h.prompt(p, "delivery-1", "implement the plan")
	p.send(shimwire.Response{ID: first.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	p.send(shimwire.AgentEnd{})
	p.writeRaw(`{"type":"prompt_result","id":"` + first.ID + `","agentInvoked":true,"status":"completed","turnSequence":7}` + "\n")
	for _, want := range []Event{
		TurnEnd{Claim: testClaim, Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: first.ID, AgentInvoked: true, Status: "completed", TurnSequence: 7, Generation: testGeneration},
	} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
}

func TestAPromptResultCarriesItsCodeToTheSupervisor(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	first, result := h.prompt(p, "delivery-1", "implement the plan")
	p.send(shimwire.Response{ID: first.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	p.send(shimwire.AgentEnd{})
	p.writeRaw(`{"type":"prompt_result","id":"` + first.ID + `","agentInvoked":true,"status":"error","sessionSettled":true,` +
		`"error":{"message":"503 cyber_policy: synthetic refusal text","provider":"openai","model":"gpt-5.5","retryable":false,"code":"cyber_policy","httpStatus":503}}` + "\n")
	for _, want := range []Event{
		TurnEnd{Claim: testClaim, Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", SendID: first.ID, AgentInvoked: true, Status: "error", Error: "503 cyber_policy: synthetic refusal text",
			HTTPStatus: 503, Provider: "openai", Model: "gpt-5.5", Code: "cyber_policy", Generation: testGeneration},
	} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
}

func TestAStartThatPrecedesTheAckIsStillEmitted(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want TurnStart", event)
	}
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
}

func TestALateRefusalIsOneEventCarryingTheDeliveryID(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	conn := h.conn()
	p.send(shimwire.AgentStart{})
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
	p.conn.Close()
	want := []Event{
		TurnStart{Claim: testClaim},
		LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, Error: "Agent is busy", Outcome: runtime.OutcomeUnrecognised,
			ConnSequence: conn.Sequence()},
		Closed{Claim: testClaim, Generation: testGeneration},
	}
	var got []Event
	for range want {
		got = append(got, h.next())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
	logs := h.logs.Lines()
	if len(logs) != 3 ||
		!strings.HasPrefix(logs[0], "worker-stream: prompt refused after its acknowledgement") ||
		!strings.Contains(logs[0], "deliveryId=delivery-1") ||
		!strings.HasPrefix(logs[1], "worker-stream: the agent refused a prompt with no machine-readable code") ||
		!strings.HasPrefix(logs[2], "worker-stream: refusal for a prompt request this connection is not waiting on") {
		t.Fatalf("logs = %q, want the late refusal, that it carried no code, and then the unattributable repeat", logs)
	}
}

func TestARefusalOfAPromptWhoseWaitRanOutIsOneUnansweredEvent(t *testing.T) {
	for _, test := range []struct {
		name    string
		success bool
	}{
		{name: "a late refusal then a repeat", success: false},
		{name: "a late success then a refusal and its repeat", success: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: 300 * time.Millisecond})
			p := h.connect(testToken)
			frame, result := h.prompt(p, "delivery-1", "verify #41")
			if err := awaitResult(t, result); !errors.Is(err, runtime.ErrPromptUnanswered) {
				t.Fatalf("Prompt with no answer within its wait = %v, want runtime.ErrPromptUnanswered", err)
			}
			conn := h.conn()
			refusal := shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"}
			if test.success {
				p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
			}
			p.send(refusal)
			p.send(refusal)
			p.conn.Close()
			want := []Event{
				LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, Error: "Agent is busy",
					Outcome: runtime.OutcomeUnrecognised, Unanswered: true, ConnSequence: conn.Sequence()},
				Closed{Claim: testClaim, Generation: testGeneration},
			}
			for _, event := range want {
				if got := h.next(); got != event {
					t.Fatalf("event = %#v, want %#v", got, event)
				}
			}
			if rest := h.stop(); len(rest) != 0 {
				t.Fatalf("further events = %#v, want none", rest)
			}
		})
	}
}

func TestARefusalForNoAcknowledgedPromptEmitsNothingAndLogsOnce(t *testing.T) {
	refusal := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"}
	}
	for _, test := range []struct {
		name  string
		drive func(h *harness, p *peer) (*peer, string)
	}{
		{"an unknown request id", func(h *harness, p *peer) (*peer, string) {
			return p, "never-sent"
		}},
		{"after the turn ended", func(h *harness, p *peer) (*peer, string) {
			frame, result := h.prompt(p, "delivery-1", "verify #41")
			p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
			if err := awaitResult(h.t, result); err != nil {
				h.t.Fatalf("Prompt: %v", err)
			}
			p.send(shimwire.AgentStart{})
			p.send(shimwire.AgentEnd{})
			h.next()
			h.next()
			return p, frame.ID
		}},
		{"after a later prompt superseded it", func(h *harness, p *peer) (*peer, string) {
			first, result := h.prompt(p, "delivery-1", "verify #41")
			p.send(shimwire.Response{ID: first.ID, Command: shimwire.TypePrompt, Success: true})
			if err := awaitResult(h.t, result); err != nil {
				h.t.Fatalf("Prompt: %v", err)
			}
			conn := h.conn()
			async(func() error { return conn.Prompt(context.Background(), runtime.NewSend("delivery-2"), "verify #42") })
			p.expect(shimwire.TypePrompt)
			return p, first.ID
		}},
		{"after its caller gave up its wait", func(h *harness, p *peer) (*peer, string) {
			conn := h.conn()
			ctx, cancel := context.WithCancel(context.Background())
			result := async(func() error { return conn.Prompt(ctx, runtime.NewSend("delivery-1"), "verify #41") })
			p.negotiate()
			frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
			cancel()
			if err := awaitResult(h.t, result); !errors.Is(err, context.Canceled) || errors.Is(err, runtime.ErrPromptUnanswered) {
				h.t.Fatalf("Prompt whose caller gave up = %v, want context.Canceled and not runtime.ErrPromptUnanswered", err)
			}
			return p, frame.ID
		}},
		{"after a refusal answered its request", func(h *harness, p *peer) (*peer, string) {
			frame, result := h.prompt(p, "delivery-1", "verify #41")
			p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "busy", Code: shimwire.CodeSessionBusy})
			if err := awaitResult(h.t, result); !errors.Is(err, runtime.ErrPromptRefused) {
				h.t.Fatalf("Prompt = %v, want the refusal", err)
			}
			return p, frame.ID
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p, id := test.drive(h, h.connect(testToken))
			p.send(refusal(id))
			p.conn.Close()
			if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
				t.Fatalf("event = %#v, want only Closed", event)
			}
			logs := h.logs.Lines()
			if len(logs) != 1 || !strings.HasPrefix(logs[0], "worker-stream: refusal for a prompt request this connection is not waiting on") {
				t.Fatalf("logs = %q, want one line for the unattributable refusal", logs)
			}
		})
	}
}

func TestARefusalReplayedOnAReplacementConnectionNamesItsDelivery(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	first := h.conn()
	p.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	replacement := h.connect(testToken)
	replaced := h.conn()
	replacement.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
	replacement.conn.Close()
	want := []Event{
		LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, Error: "Agent is busy", Outcome: runtime.OutcomeUnrecognised,
			Replayed: true, ConnSequence: replaced.Sequence()},
		Closed{Claim: testClaim, Generation: testGeneration},
	}
	var got []Event
	for range want {
		got = append(got, h.next())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
	if first.Sequence() == 0 || replaced.Sequence() <= first.Sequence() {
		t.Fatalf("sequences: first %d, replacement %d; want the replacement's larger", first.Sequence(), replaced.Sequence())
	}
}

func TestALateRefusalNamesTheTimedOutSend(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rpcTimeout time.Duration
		prompt     func(h *harness, p *peer) (shimwire.Prompt, <-chan error)
	}{
		{name: "its RPC timeout", rpcTimeout: time.Second, prompt: func(h *harness, p *peer) (shimwire.Prompt, <-chan error) {
			return h.prompt(p, "delivery-1", "verify #41")
		}},
		{name: "its caller's deadline", prompt: func(h *harness, p *peer) (shimwire.Prompt, <-chan error) {
			conn := h.conn()
			negotiated := async(func() error { return conn.Negotiate(context.Background()) })
			p.negotiate()
			if err := awaitResult(h.t, negotiated); err != nil {
				h.t.Fatalf("Negotiate: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			h.t.Cleanup(cancel)
			result := async(func() error { return conn.Prompt(ctx, runtime.NewSend("delivery-1"), "verify #41") })
			return p.expect(shimwire.TypePrompt).(shimwire.Prompt), result
		}},
		{name: "its RPC timeout, a later prompt acknowledged before the refusal", rpcTimeout: time.Second,
			prompt: func(h *harness, p *peer) (shimwire.Prompt, <-chan error) {
				first, result := h.prompt(p, "delivery-1", "verify #41")
				ranOut := awaitResult(h.t, result)
				conn := h.conn()
				later := async(func() error { return conn.Prompt(context.Background(), runtime.NewSend("delivery-2"), "verify #42") })
				frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
				p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
				if err := awaitResult(h.t, later); err != nil {
					h.t.Fatalf("the later Prompt: %v", err)
				}
				ended := make(chan error, 1)
				ended <- ranOut
				return first, ended
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: tc.rpcTimeout})
			p := h.connect(testToken)
			conn := h.conn()
			frame, result := tc.prompt(h, p)
			if err := awaitResult(t, result); !errors.Is(err, runtime.ErrPromptUnanswered) {
				t.Fatalf("Prompt = %v, want runtime.ErrPromptUnanswered", err)
			}
			p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "busy", Code: shimwire.CodeSessionBusy})
			p.conn.Close()
			want := []Event{
				LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", SendID: frame.ID, Error: "busy", Outcome: runtime.OutcomeAgentBusy,
					Unanswered: true, ConnSequence: conn.Sequence()},
				Closed{Claim: testClaim, Generation: testGeneration},
			}
			var got []Event
			for {
				event := h.next()
				got = append(got, event)
				if _, closed := event.(Closed); closed {
					break
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("events = %#v, want %#v", got, want)
			}
			var lines []string
			for _, line := range h.logs.Lines() {
				if strings.Contains(line, "refus") {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "worker-stream: prompt refused after its send's wait ran out") ||
				!strings.Contains(lines[0], "replayed=false") {
				t.Fatalf("lines of the refusal = %q, want one naming its delivery, not replayed", lines)
			}
		})
	}
}

func TestAnAnswerTheReaderTookAsTheWaitEndedIsTheAnswer(t *testing.T) {
	refusal := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: false, Error: "busy", Code: shimwire.CodeSessionBusy}
	}
	for _, tc := range []struct {
		name   string
		taken  func(id string) shimwire.Frame
		cause  error
		marked bool
	}{
		{name: "a refusal taken as the bound ran out", cause: runtime.ErrNoAnswer,
			taken: func(id string) shimwire.Frame { return refusal(id) }},
		{name: "a success taken as the caller's deadline passed", cause: context.DeadlineExceeded,
			taken: func(id string) shimwire.Frame {
				return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
			}},
		{name: "still waited on as the bound ran out", cause: runtime.ErrNoAnswer, marked: true},
		{name: "still waited on as its caller gave up", cause: context.Canceled},
		{name: "a success taken as the connection closed", cause: ErrClosed,
			taken: func(id string) shimwire.Frame {
				return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
			}},
		{name: "still waited on as the connection closed", cause: ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			h.connect(testToken)
			conn := h.conn()
			send := runtime.NewSend("delivery-1")
			frame := shimwire.Prompt{ID: send.ID, DeliveryID: "delivery-1", Message: "verify #41"}
			answer := make(chan shimwire.Frame, 1)
			conn.mu.Lock()
			conn.sent[send.ID] = struct{}{}
			if tc.taken == nil {
				conn.pending[send.ID] = pendingRequest{answer: answer, deliveryID: "delivery-1"}
			} else {
				answer <- tc.taken(send.ID)
			}
			conn.mu.Unlock()

			got, err := conn.waitEnded(frame, send.ID, "delivery-1", answer, tc.cause)

			conn.mu.Lock()
			_, waiting := conn.pending[send.ID]
			_, marked := conn.unanswered[send.ID]
			conn.mu.Unlock()
			if waiting || marked != tc.marked {
				t.Fatalf("after the wait: waited on %t, marked %t; want waited on false, marked %t", waiting, marked, tc.marked)
			}
			if tc.taken != nil {
				if want := tc.taken(send.ID); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("waitEnded = %#v, %v; want the answer the reader took, %#v", got, err, want)
				}
				return
			}
			var written *writtenError
			if got != nil || !errors.As(err, &written) || !errors.Is(err, tc.cause) {
				t.Fatalf("waitEnded = %#v, %v; want a written request's error carrying %v", got, err, tc.cause)
			}
		})
	}
}

func TestChunkSequencesInterleavedWithWholeFramesReassemble(t *testing.T) {
	paneBubble(t, func(t *testing.T, h *harness) {
		p := h.connect(testToken)
		conn := h.conn()

		p.send(shimwire.AgentStart{})
		p.sendChunked("agent-end-1", agentEndFrame(t, 3<<20+17))
		var state runtime.ConnState
		result := async(func() error {
			var err error
			state, err = conn.GetState(context.Background())
			return err
		})
		p.negotiate()
		request := p.expect(shimwire.TypeGetState).(shimwire.GetState)
		p.send(shimwire.AgentStart{})
		big := `{"id":"` + request.ID + `","type":"response","command":"get_state","success":true,"data":{"isStreaming":true,"pad":"` +
			strings.Repeat("y", shimwire.MaxFrameBytes) + `"}}`
		p.sendChunked("state-1", []byte(big))
		p.sendChunked("agent-end-2", agentEndFrame(t, shimwire.MaxFrameBytes+5))

		if err := awaitResult(t, result); err != nil {
			t.Fatalf("GetState answered by a chunked response: %v", err)
		}
		if !state.IsStreaming {
			t.Fatal("GetState lost the chunked answer's isStreaming")
		}
		want := []Event{TurnStart{Claim: testClaim}, TurnEnd{Claim: testClaim, Generation: testGeneration}, TurnStart{Claim: testClaim}, TurnEnd{Claim: testClaim, Generation: testGeneration}}
		var got []Event
		for range want {
			got = append(got, h.next())
		}
		if !slices.Equal(got, want) {
			t.Fatalf("events = %#v, want %#v", got, want)
		}
		if lines := h.logs.Lines(); len(lines) != 0 {
			t.Fatalf("logs = %q, want none", lines)
		}
	})
}

func TestAWholeFrameInterruptingASequenceDropsTheSequence(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	chunks, err := shimwire.SplitChunks("agent-end-1", agentEndFrame(t, 3<<20))
	if err != nil {
		t.Fatal(err)
	}
	p.send(chunks[0])
	p.send(chunks[1])
	p.send(shimwire.AgentStart{})
	for _, chunk := range chunks[2:] {
		p.send(chunk)
	}
	p.send(shimwire.AgentEnd{})
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want the interrupting TurnStart", event)
	}
	if event := h.next(); event != (TurnEnd{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want the plain agent_end's TurnEnd and nothing from the dropped sequence", event)
	}
	logs := h.logs.Lines()
	if len(logs) == 0 || !strings.Contains(logs[0], "abandoned after 2 of") {
		t.Fatalf("logs = %q, want the abandoned sequence named first", logs)
	}
}

func TestTheHelloAckAnnouncesTurnEndAcksAndANumberedTurnEndIsAcknowledged(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.dial()
	p.send(shimwire.Hello2{BootToken: testToken})
	if ack := p.expect(shimwire.TypeHelloAck).(shimwire.HelloAck); !ack.TurnEndAcks {
		t.Fatalf("hello_ack = %#v, want it to say the daemon acknowledges turn ends", ack)
	}
	if event, ok := h.next().(Hello); !ok {
		t.Fatalf("first event = %#v, want Hello", event)
	}
	p.send(shimwire.AgentEnd{TurnEnd: 7})
	p.send(shimwire.AgentEnd{})
	for _, want := range []Event{TurnEnd{Claim: testClaim, Number: 7, Generation: testGeneration}, TurnEnd{Claim: testClaim, Generation: testGeneration}} {
		if event := h.next(); event != want {
			t.Fatalf("event = %#v, want %#v", event, want)
		}
	}
	if err := h.conn().AckTurnEnd(context.Background(), 7); err != nil {
		t.Fatalf("AckTurnEnd: %v", err)
	}
	if ack := p.expect(shimwire.TypeTurnEndAck).(shimwire.TurnEndAck); ack.TurnEnd != 7 {
		t.Fatalf("turn_end_ack = %#v, want turn end 7", ack)
	}
}

func TestGetStateReadsIsStreaming(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		conn := h.conn()
		var state runtime.ConnState
		result := async(func() error {
			var err error
			state, err = conn.GetState(context.Background())
			return err
		})
		p.negotiate()
		request := p.expect(shimwire.TypeGetState).(shimwire.GetState)
		p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeGetState, Success: true,
			Data: mustJSON(t, map[string]any{"isStreaming": streaming, "model": "m"})})
		if err := awaitResult(t, result); err != nil || state.IsStreaming != streaming {
			t.Fatalf("GetState = %#v, %v; want IsStreaming %v", state, err, streaming)
		}
	}
}

func TestGetStateRefusesAnAnswerWithoutIsStreaming(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result := async(func() error { _, err := conn.GetState(context.Background()); return err })
	p.negotiate()
	request := p.expect(shimwire.TypeGetState).(shimwire.GetState)
	p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeGetState, Success: true, Data: mustJSON(t, map[string]any{"model": "m"})})
	if err := awaitResult(t, result); err == nil {
		t.Fatal("GetState read an answer without isStreaming as a state")
	}
}

func TestNegotiationIsSentOnceAheadOfTheFirstAgentRequest(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result := async(func() error { return conn.Negotiate(context.Background()) })
	p.negotiate()
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Negotiate: %v", err)
	}
	if err := awaitResult(t, async(func() error { return conn.Negotiate(context.Background()) })); err != nil {
		t.Fatalf("a second Negotiate: %v", err)
	}
	result = async(func() error { return conn.Prompt(context.Background(), runtime.NewSend("delivery-1"), "verify #41") })
	frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
}

func TestANegotiationOMPRefusesFailsTheRequestBehindIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result := async(func() error { return conn.Prompt(context.Background(), runtime.NewSend("delivery-1"), "verify #41") })
	request := p.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeNegotiateProtocol, Success: false, Error: "unsupported"})
	err := awaitResult(t, result)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Command != shimwire.TypeNegotiateProtocol {
		t.Fatalf("Prompt behind a refused negotiation = %v, want its RefusedError", err)
	}
	result = async(func() error { return conn.Prompt(context.Background(), runtime.NewSend("delivery-1"), "verify #41") })
	p.negotiate()
	frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt after a successful negotiation: %v", err)
	}
}

func TestAnAnswerForAnotherCommandIsAnError(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result := async(func() error { return conn.Negotiate(context.Background()) })
	request := p.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err == nil {
		t.Fatal("Negotiate accepted a prompt response as its answer")
	}
}

func TestShutdownWritesTheFrame(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	if err := conn.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	p.expect(shimwire.TypeShutdown)
	p.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	if err := conn.Shutdown(context.Background()); !isClosed(err) {
		t.Fatalf("Shutdown on a closed connection = %v, want ErrClosed", err)
	}
}

func TestARefusalCarriesABoundedPartOfWhatTheShimWrote(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"

	t.Run("a refusal of a token read the pane wrote whole", func(t *testing.T) {
		t.Parallel()
		paneBubble(t, func(t *testing.T, h *harness) {
			p := h.connect(testToken)
			conn := h.conn()
			wrote := mark + strings.Repeat("Q", 1<<20)

			result := async(func() error {
				_, err := conn.AgentSecretsToken(context.Background())
				return err
			})
			request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
			p.sendChunked("token-refused-1", mustJSON(t, shimwire.AgentSecretsTokenResult{ID: request.ID, OK: false, Error: wrote}))
			err := awaitResult(t, result)

			var refused *RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("AgentSecretsToken = %v, want a RefusedError carrying the shim's words", err)
			}
			paneusertest.CutToTheBound(t, refused.Reason, mark, "Q", len(wrote))
			paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(wrote))
		})
	})

	for _, tc := range []struct {
		name   string
		answer func(id, reason string) shimwire.Frame
	}{
		{"the shim refuses an unpushed-work read", func(id, reason string) shimwire.Frame {
			return shimwire.ReadUnpushedResult{ID: id, Error: reason}
		}},
		{"the harness refuses a forwarded unpushed-work read", func(id, reason string) shimwire.Frame {
			return shimwire.Response{ID: id, Command: shimwire.TypeReadUnpushed, Error: reason}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			paneBubble(t, func(t *testing.T, h *harness) {
				p := h.connect(testToken)
				conn := h.conn()
				wrote := mark + strings.Repeat("Q", 1<<20)
				result := async(func() error {
					_, err := conn.ReadUnpushed(context.Background(), runtime.UnpushedRead{Issue: "ACME-1"}, 3*time.Second)
					return err
				})
				request := p.expect(shimwire.TypeReadUnpushed).(shimwire.ReadUnpushed)
				p.sendChunked("unpushed-refused-1", mustJSON(t, tc.answer(request.ID, wrote)))
				err := awaitResult(t, result)
				var refused *RefusedError
				if !errors.As(err, &refused) || refused.Command != shimwire.TypeReadUnpushed || refused.Outcome != "" {
					t.Fatalf("ReadUnpushed = %v, want a read-unpushed refusal carrying no turn outcome", err)
				}
				paneusertest.CutToTheBound(t, refused.Reason, mark, "Q", len(wrote))
				paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(wrote))
			})
		})
	}

	t.Run("a refusal of a workspace read the shim cut to its two ends", func(t *testing.T) {
		t.Parallel()
		lock := filepath.Join(t.TempDir(), "index.lock")
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		failure := "error: cannot lock ref 'refs/heads/main': Unable to create '" + lock + "': File exists."
		note := workspace.StaleGitLockNote(failure, time.Now())
		const lastSentence = "If the lock is still there after that time, tell the issue's architect."
		reason := shimwire.CutAnswerError("Command failed (exit 1): jj git fetch\n" + mark + strings.Repeat("Q", 1<<20) + "\n" + failure + "\n" + note)
		if !strings.HasSuffix(note, lastSentence) || !strings.HasSuffix(reason, lastSentence) || !strings.Contains(reason, " bytes cut] ") {
			t.Fatalf("test setup: the shim's answer is %d bytes ending %q, want one the shim cut, ending in the note's last sentence %q",
				len(reason), reason[max(0, len(reason)-120):], lastSentence)
		}
		paneBubble(t, func(t *testing.T, h *harness) {
			p := h.connect(testToken)
			conn := h.conn()

			result := async(func() error {
				_, err := conn.WorkspaceWork(context.Background(), "INFRA-945", time.Minute, nil)
				return err
			})
			request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
			p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: false, Error: reason})
			err := awaitResult(t, result)

			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Command != shimwire.TypeWorkspaceWork {
				t.Fatalf("WorkspaceWork = %v, want a RefusedError of %s carrying the shim's words", err, shimwire.TypeWorkspaceWork)
			}
			for _, said := range []string{refused.Reason, err.Error()} {
				if !strings.Contains(said, reason) || !strings.Contains(said, mark) || !strings.HasSuffix(said, lastSentence) || strings.Count(said, "Q") > paneuser.LineKept {
					t.Errorf("the refusal says %d bytes whose middle reads %q, want the shim's answer as it cut it, %d bytes whose middle reads %q, at most %d of them of what the pane wrote, ending in the note's last sentence %q",
						len(said), middleOf(said), len(reason), middleOf(reason), paneuser.LineKept, lastSentence)
				}
			}
		})
	})
}

func paneBubble(t *testing.T, test func(t *testing.T, h *harness)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		test(t, startListener(t, harnessOptions{pipe: true}))
	})
}

func TestARefusalTheShimCutKeepsTheShimsCount(t *testing.T) {
	t.Parallel()
	const start = "Command failed (exit 1): jj log\n"
	reason := start + strings.Repeat("Q", 10026-len(start))
	answered := shimwire.CutAnswerError(reason)
	if len(answered) >= len(reason) {
		t.Fatalf("test setup: the shim answered %d bytes of a reason of %d, want them cut", len(answered), len(reason))
	}
	for _, row := range []struct {
		name string
		ask  func(t *testing.T, p *peer, conn *Conn) error
	}{
		{"a refusal of a workspace read", func(t *testing.T, p *peer, conn *Conn) error {
			result := async(func() error {
				_, err := conn.WorkspaceWork(context.Background(), "INFRA-945", time.Minute, nil)
				return err
			})
			request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
			p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: false, Error: answered})
			return awaitResult(t, result)
		}},
		{"a refusal of a token read", func(t *testing.T, p *peer, conn *Conn) error {
			result := async(func() error {
				_, err := conn.AgentSecretsToken(context.Background())
				return err
			})
			request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
			p.send(shimwire.AgentSecretsTokenResult{ID: request.ID, OK: false, Error: answered})
			return awaitResult(t, result)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			err := row.ask(t, p, h.conn())
			var refused *RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("the request answered %v, want a RefusedError carrying the shim's words", err)
			}
			if refused.Reason != answered || !strings.Contains(err.Error(), answered) {
				t.Errorf("the refusal carries %d bytes whose middle reads %q, want the shim's %d bytes as it answered them, whose middle reads %q",
					len(refused.Reason), middleOf(refused.Reason), len(answered), middleOf(answered))
			}
		})
	}
}

func middleOf(text string) string {
	return text[max(0, len(text)/2-60):min(len(text), len(text)/2+60)]
}

func TestWhatTheWorkersOhMyPiWroteIsCarriedCutToTheBound(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"
	wrote := mark + strings.Repeat("Q", 1<<19)
	h := startListener(t, harnessOptions{})
	p, frame := h.prompted()
	p.send(shimwire.Raw{Type: "extension_error", JSON: mustJSON(t, map[string]string{"type": "extension_error", "extensionPath": "/opt/legion/pi-legion/dist/legion.js", "event": "session_start", "error": wrote})})
	p.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: false, Error: &shimwire.PromptError{Message: wrote, Code: "no_model"}})
	got := nextAs[PromptResult](t, h)
	paneusertest.CutToTheBound(t, got.Error, mark, "Q", len(wrote))
	cutOnTheLine(t, h.logged("worker-stream: an extension of the worker's Oh My Pi failed"), mark, "Q", len(wrote))
}

func TestEveryTextAPanesShimSendsReachesItsReaderCutToTheBound(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"
	wrote := mark + strings.Repeat("Q", 1<<20)
	for _, row := range []struct {
		name string
		send func(t *testing.T, h *harness) (texts, lines []string)
	}{
		{"a late refusal's code, on the line that logs it", func(t *testing.T, h *harness) ([]string, []string) {
			p, frame := h.prompted()
			p.sendChunked("late-refusal", mustJSON(t, shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Error: "Agent is busy", Code: wrote}))
			nextAs[LateRefusal](t, h)
			return nil, []string{h.logged("worker-stream: prompt refused after its acknowledgement")}
		}},
		{"a refusal replayed from an earlier connection: its send id and the delivery it names", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			id := wrote + runtime.SendSeparator + "x"
			p.sendChunked("replayed-refusal", mustJSON(t, shimwire.Response{ID: id, Command: shimwire.TypePrompt, Error: "Agent is busy", Code: shimwire.CodeSessionBusy}))
			refusal := nextAs[LateRefusal](t, h)
			paneusertest.CutToTheBound(t, refusal.SendID, mark, "Q", len(id))
			return []string{refusal.DeliveryID, h.logged("worker-stream: a refusal replayed from an earlier connection names its delivery")}, nil
		}},
		{"a refusal nobody waits on: its request id, on the line that logs it", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			p.sendChunked("unattributed-refusal", mustJSON(t, shimwire.Response{ID: wrote, Command: shimwire.TypePrompt, Error: "Agent is busy"}))
			p.send(shimwire.AgentStart{})
			nextAs[TurnStart](t, h)
			return nil, []string{h.logged("worker-stream: refusal for a prompt request this connection is not waiting on")}
		}},
		{"a prompt's result: its error's provider, model and code", func(t *testing.T, h *harness) ([]string, []string) {
			p, frame := h.prompted()
			p.sendChunked("prompt-result", mustJSON(t, shimwire.PromptResult{ID: frame.ID, AgentInvoked: true,
				Error: &shimwire.PromptError{Message: "The provider refused the request.", Provider: wrote, Model: wrote, Code: wrote}}))
			result := nextAs[PromptResult](t, h)
			return []string{result.Provider, result.Model, result.Code}, nil
		}},
		{"a turn's start: its delivery id", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			p.sendChunked("turn-start", mustJSON(t, shimwire.AgentStart{DeliveryID: wrote}))
			return []string{nextAs[TurnStart](t, h).DeliveryID}, nil
		}},
		{"a tool step's start and end: its tool's name and its call id", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			p.sendChunked("tool-start", mustJSON(t, shimwire.ToolExecutionStart{ToolCallID: wrote, ToolName: wrote, Args: json.RawMessage(`{}`)}))
			p.sendChunked("tool-end", mustJSON(t, shimwire.ToolExecutionEnd{ToolCallID: wrote, ToolName: wrote}))
			start, end := nextAs[ToolStep](t, h), nextAs[ToolStep](t, h)
			return []string{start.Tool, start.CallID, end.Tool, end.CallID}, nil
		}},
		{"a message's end: the provider and the model that answered", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			p.sendChunked("message-end", mustJSON(t, map[string]any{"type": "message_end",
				"message": map[string]string{"role": "assistant", "provider": wrote, "model": wrote}}))
			answered := nextAs[Answered](t, h)
			return []string{answered.Provider, answered.Model}, nil
		}},
		{"a response to another command: the command, in the request's error", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			conn := h.conn()
			result := async(func() error {
				_, err := conn.GetState(context.Background())
				return err
			})
			p.negotiate()
			request := p.expect(shimwire.TypeGetState).(shimwire.GetState)
			p.sendChunked("another-command", mustJSON(t, shimwire.Response{ID: request.ID, Command: wrote, Success: true}))
			err := awaitResult(t, result)
			if err == nil {
				t.Fatal("GetState answered by a response to another command answered no error")
			}
			return []string{err.Error()}, nil
		}},
		{"a read of the launch's totals: the models they name", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connectCounting()
			result, got := readModelTotals(context.Background(), h.conn())
			request := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
			p.sendChunked("totals", mustJSON(t, shimwire.ModelTotalsResult{ID: request.ID, OK: true,
				Totals: &shimwire.Totals{Read: 1, SetModel: wrote, Counts: []shimwire.ModelCount{{Model: wrote, Calls: 1}}}}))
			if err := awaitResult(t, result); err != nil {
				t.Fatalf("ModelTotals: %v", err)
			}
			return []string{got.Totals.SetModel, got.Totals.Counts[0].Model}, nil
		}},
		{"a launch's final totals: the models they name", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connectCounting()
			p.sendChunked("final-totals", mustJSON(t, shimwire.ModelTotalsFinal{
				Totals: shimwire.Totals{Read: 1, SetModel: wrote, Counts: []shimwire.ModelCount{{Model: wrote, Calls: 1}}}}))
			final := nextAs[FinalTotals](t, h)
			return []string{final.Totals.SetModel, final.Totals.Counts[0].Model}, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			paneBubble(t, func(t *testing.T, h *harness) {
				texts, lines := row.send(t, h)
				for _, said := range texts {
					paneusertest.CutToTheBound(t, said, mark, "Q", len(wrote))
				}
				for _, line := range lines {
					cutOnTheLine(t, line, mark, "Q", len(wrote))
				}
			})
		})
	}
}

func TestTotalsRefusedForAModelTheyNameQuoteAShortPartOfItsName(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"
	wrote := mark + strings.Repeat("Q", 1<<20)
	refused := shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{{Model: wrote, Calls: 0}}}
	paneBubble(t, func(t *testing.T, h *harness) {
		p := h.connectCounting()

		result, _ := readModelTotals(context.Background(), h.conn())
		request := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
		p.sendChunked("refused-totals", mustJSON(t, shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &refused}))
		err := awaitResult(t, result)
		if !errors.Is(err, shimwire.ErrMalformedFrame) {
			t.Fatalf("ModelTotals answered by totals that count a model with no call = %v, want ErrMalformedFrame", err)
		}
		p.sendChunked("refused-final", mustJSON(t, shimwire.ModelTotalsFinal{Totals: refused}))
		p.send(shimwire.AgentStart{})
		nextAs[TurnStart](t, h)

		for _, said := range []string{err.Error(), h.logged("worker-stream: dropped a model_totals_final frame that is not valid")} {
			if kept := strings.Count(said, "Q"); !strings.Contains(said, mark) || kept > paneuser.LineKept {
				t.Errorf("the refusal says %d bytes, %d of them of the %d the shim wrote, want a part of the model's name of at most %d", len(said), kept, len(wrote), paneuser.LineKept)
			}
		}
	})
}

func (h *harness) prompted() (*peer, shimwire.Prompt) {
	h.t.Helper()
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify #41")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(h.t, result); err != nil {
		h.t.Fatalf("Prompt: %v", err)
	}
	return p, frame
}

func nextAs[E Event](t *testing.T, h *harness) E {
	t.Helper()
	event := h.next()
	got, ok := event.(E)
	if !ok {
		t.Fatalf("the next event is a %T, want a %T", event, got)
	}
	return got
}

func (h *harness) logged(message string) string {
	h.t.Helper()
	lines := h.logs.Lines()
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], message) {
			return lines[i]
		}
	}
	h.t.Fatalf("no line logged begins %q; the log holds %d lines", message, len(lines))
	return ""
}

func cutOnTheLine(t *testing.T, line, mark, fill string, wrote int) {
	t.Helper()
	kept := strings.Count(line, fill)
	switch cut := fmt.Sprintf("%s=%d", paneuser.CutBytesKey, wrote-paneuser.LineKept); {
	case !strings.Contains(line, mark):
		t.Fatalf("the stream logged %d bytes that hold nothing of the %d the shim wrote (%.200q…), want a bounded part of them", len(line), wrote, line)
	case kept > paneuser.LineKept:
		t.Errorf("the stream logged %d bytes of the %d the shim wrote, want at most %d (paneuser.LineKept)", kept, wrote, paneuser.LineKept)
	case !strings.Contains(line, cut):
		t.Errorf("the stream logged %d bytes of the %d the shim wrote and no %q, want the bytes it cut named", kept, wrote, cut)
	}
}

func TestAnUnansweredWorkspaceReadEndsAtItsBudgetAndTheRPCTimeout(t *testing.T) {
	const timeout, rpcTimeout = 200 * time.Millisecond, 150 * time.Millisecond
	h := startListener(t, harnessOptions{rpcTimeout: rpcTimeout})
	p := h.connect(testToken)
	conn := h.conn()
	read := func() <-chan error {
		return async(func() error {
			_, err := conn.WorkspaceWork(context.Background(), "INFRA-945", timeout, nil)
			return err
		})
	}
	commit := strings.Repeat("c", 40)
	answer := func(id string) shimwire.Frame {
		return shimwire.WorkspaceWorkResult{ID: id, OK: true, Head: commit, Commits: []string{commit}, Count: 1}
	}

	began := time.Now()
	result := read()
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	if request.TimeoutMs != int(timeout.Milliseconds()) {
		t.Fatalf("the shim was told a budget of %d ms, want %d", request.TimeoutMs, timeout.Milliseconds())
	}
	err := awaitResult(t, result)
	waited := time.Since(began)
	var refused *RefusedError
	if !errors.Is(err, runtime.ErrNoAnswer) || errors.As(err, &refused) || errors.Is(err, runtime.ErrShimCannotReadWorkspace) || isClosed(err) {
		t.Fatalf("a workspace read that the shim never answered = %v, want runtime.ErrNoAnswer, and neither a refusal nor a close", err)
	}
	if waited < timeout+rpcTimeout {
		t.Fatalf("a workspace read that the shim never answered returned after %s, before its budget and the RPC timeout, %s, had passed", waited, timeout+rpcTimeout)
	}

	p.send(answer(request.ID))
	result = read()
	next := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	p.send(answer(next.ID))
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("a workspace read after the unanswered one = %v, want the shim's answer on the same connection", err)
	}
	if h.conn() != conn {
		t.Fatal("the claim's connection after the unanswered read is not the same open connection")
	}
}

func TestReadUnpushedAsksTheShimAndReadsItsResult(t *testing.T) {
	asked := runtime.UnpushedRead{
		Issue: "ACME-945", Merged: true, Sessions: []string{"019a3f2e.implementer", "ses_reviewer"},
		MergedHeads: []string{"0123456789abcdef0123456789abcdef01234567"},
	}
	read := func(t *testing.T, answer func(id string) shimwire.Frame) (shimwire.ReadUnpushed, runtime.UnpushedWork, error) {
		t.Helper()
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		var work runtime.UnpushedWork
		result := async(func() (err error) {
			work, err = h.conn().ReadUnpushed(context.Background(), asked, 3*time.Second)
			return err
		})
		request := p.expect(shimwire.TypeReadUnpushed).(shimwire.ReadUnpushed)
		p.send(answer(request.ID))
		return request, work, awaitResult(t, result)
	}
	t.Run("the shim's count and flag", func(t *testing.T) {
		request, work, err := read(t, func(id string) shimwire.Frame {
			return shimwire.ReadUnpushedResult{ID: id, OK: true, Commits: 2, WorkingCopyChanged: true}
		})
		if request.ID == "" || request.Issue != asked.Issue || !request.Merged || !slices.Equal(request.Sessions, asked.Sessions) ||
			!slices.Equal(request.MergedHeads, asked.MergedHeads) || request.TimeoutMs != 3000 {
			t.Fatalf("read-unpushed frame = %#v, want %+v within 3000 ms", request, asked)
		}
		if err != nil || work != (runtime.UnpushedWork{Commits: 2, WorkingCopyChanged: true}) {
			t.Fatalf("ReadUnpushed = %#v, %v; want the shim's 2 commits and its changed working copy", work, err)
		}
	})
	t.Run("a session name the frame's rule refuses", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		h.connect(testToken)
		refused := runtime.UnpushedRead{Issue: "ACME-945", Sessions: []string{`ses") | all() | ("`}}
		if _, err := h.conn().ReadUnpushed(context.Background(), refused, 3*time.Second); !errors.Is(err, shimwire.ErrMalformedFrame) {
			t.Fatalf("ReadUnpushed of %+v = %v, want the frame refused as malformed before it is sent", refused, err)
		}
	})
	for _, tc := range []struct {
		name   string
		reason string
		answer func(id, reason string) shimwire.Frame
	}{
		{"the shim refuses the read", "worker-shim: LEGION_WORKSPACE is not set; no workspace to read for unpushed work",
			func(id, reason string) shimwire.Frame {
				return shimwire.ReadUnpushedResult{ID: id, Error: reason}
			}},
		{"an older shim forwards the read and OMP refuses the command it does not know", "Unknown command: read-unpushed",
			func(id, reason string) shimwire.Frame {
				return shimwire.Response{ID: id, Command: shimwire.TypeReadUnpushed, Success: false, Error: reason}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, work, err := read(t, func(id string) shimwire.Frame { return tc.answer(id, tc.reason) })
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Command != shimwire.TypeReadUnpushed {
				t.Fatalf("ReadUnpushed = %#v, %v; want a RefusedError naming %s", work, err, shimwire.TypeReadUnpushed)
			}
			if reason := runtime.RefusalReason(err); reason != tc.reason {
				t.Fatalf("runtime.RefusalReason(%v) = %q, want the far side's words %q", err, reason, tc.reason)
			}
			if frame, want := refusalFrame(err), tc.answer("", "").FrameType(); frame != want {
				t.Fatalf("the refusal names the frame %q, want %q, the one that carried it", frame, want)
			}
			for _, sentinel := range []error{runtime.ErrPromptRefused, runtime.ErrTokenRefused} {
				if errors.Is(err, sentinel) {
					t.Fatalf("a refused read is %v", sentinel)
				}
			}
		})
	}
}

func TestAgentSecretsEnrollmentIsAnsweredByTheShim(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	result := async(func() error { return h.conn().AgentSecretsEnrollment(context.Background(), "enr-1") })
	request := p.expect(shimwire.TypeAgentSecretsEnrollment).(shimwire.AgentSecretsEnrollment)
	if request.EnrollmentID != "enr-1" || request.ID == "" {
		t.Fatalf("the shim received %+v", request)
	}
	p.send(shimwire.AgentSecretsEnrollmentResult{ID: request.ID, OK: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatal(err)
	}
}

func TestAgentSecretsEnrollmentRefusalIsARefusedError(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	result := async(func() error { return h.conn().AgentSecretsEnrollment(context.Background(), "enr-1") })
	request := p.expect(shimwire.TypeAgentSecretsEnrollment).(shimwire.AgentSecretsEnrollment)
	p.send(shimwire.AgentSecretsEnrollmentResult{ID: request.ID, OK: false, Error: "key dir is read-only"})
	err := awaitResult(t, result)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Command != shimwire.TypeAgentSecretsEnrollment || refused.Reason != "key dir is read-only" ||
		refusalFrame(err) != shimwire.TypeAgentSecretsEnrollmentResult {
		t.Fatalf("err = %v, want a RefusedError with the shim's reason, from its result frame", err)
	}
}

func TestAgentSecretsEnrollmentNeedsAnID(t *testing.T) {
	h := startListener(t, harnessOptions{})
	h.connect(testToken)
	if err := h.conn().AgentSecretsEnrollment(context.Background(), ""); err == nil || !errors.Is(err, shimwire.ErrMalformedFrame) {
		t.Fatalf("err = %v, want the frame's own refusal", err)
	}
}

func TestAgentSecretsTokenIsReadByTheShim(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	var token string
	result := async(func() (err error) {
		token, err = h.conn().AgentSecretsToken(context.Background())
		return err
	})
	request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
	if request.ID == "" {
		t.Fatalf("the shim received %+v", request)
	}
	p.send(shimwire.AgentSecretsTokenResult{ID: request.ID, OK: true, PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.fresh"})
	if err := awaitResult(t, result); err != nil {
		t.Fatal(err)
	}
	if token != "eyJhbGciOiJSUzI1NiJ9.e30.fresh" {
		t.Fatalf("token %q, want the one the shim read", token)
	}
}

func TestATokenRequestTheShimCannotAnswerIsRefused(t *testing.T) {
	for name, answer := range map[string]func(id string) shimwire.Frame{
		"the shim refuses it": func(id string) shimwire.Frame {
			return shimwire.AgentSecretsTokenResult{ID: id, OK: false, Error: "agent-secrets: read the projected token /var/run/token: no such file or directory"}
		},
		"an older shim forwards it to OMP": func(id string) shimwire.Frame {
			return shimwire.Response{ID: id, Command: shimwire.TypeAgentSecretsToken, Success: false, Error: "Unknown command: agent-secrets-token"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			result := async(func() error {
				_, err := h.conn().AgentSecretsToken(context.Background())
				return err
			})
			request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
			p.send(answer(request.ID))
			err := awaitResult(t, result)
			var refused *RefusedError
			if !errors.Is(err, runtime.ErrTokenRefused) || !errors.As(err, &refused) || refused.Command != shimwire.TypeAgentSecretsToken {
				t.Fatalf("err = %v, want a RefusedError that is runtime.ErrTokenRefused", err)
			}
			if frame, want := refusalFrame(err), answer("").FrameType(); frame != want {
				t.Fatalf("the refusal names the frame %q, want %q, the one that carried it", frame, want)
			}
			if errors.Is(err, runtime.ErrPromptRefused) {
				t.Fatal("a refused token request reads as a refused prompt")
			}
		})
	}
}

func refusalFrame(err error) string {
	var refusal interface{ RefusalFrame() string }
	if errors.As(err, &refusal) {
		return refusal.RefusalFrame()
	}
	return ""
}

func readWorkspace(ctx context.Context, conn *Conn, timeout time.Duration) (<-chan error, *runtime.WorkspaceWork) {
	var got runtime.WorkspaceWork
	return async(func() (err error) {
		got, err = conn.WorkspaceWork(ctx, "INFRA-945", timeout, nil)
		return err
	}), &got
}

func olderShimRefusal(id string) shimwire.Response {
	return shimwire.Response{ID: id, Command: shimwire.TypeWorkspaceWork, Success: false, Error: "Unknown command: workspace-work"}
}

func writesNothingMore(t *testing.T, p *peer, conn *Conn) {
	t.Helper()
	result := async(func() error {
		_, err := conn.AgentSecretsToken(context.Background())
		return err
	})
	request := p.expect(shimwire.TypeAgentSecretsToken).(shimwire.AgentSecretsToken)
	p.send(shimwire.AgentSecretsTokenResult{ID: request.ID, OK: true, PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.fence"})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("the token request after the read: %v", err)
	}
}

func workspaceReads(t *testing.T, p *peer) int {
	t.Helper()
	reads := 0
	for _, line := range p.lines() {
		frame, err := shimwire.Decode([]byte(line))
		if err != nil {
			t.Fatalf("the peer read a line that is not a frame: %v", err)
		}
		if frame.FrameType() == shimwire.TypeWorkspaceWork {
			reads++
		}
	}
	return reads
}

func answerRead(t *testing.T, p *peer) runtime.WorkspaceWork {
	t.Helper()
	head, commit := strings.Repeat("c", 40), strings.Repeat("d", 40)
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head, Changed: true, Commits: []string{commit}, Count: 1})
	return runtime.WorkspaceWork{Head: head, Changed: true, Commits: []string{commit}, Count: 1}
}

func TestWorkspaceReadRejectsALegacyCleanAnswer(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	const head = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	result, _ := readWorkspace(context.Background(), conn, time.Minute)
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head})
	if err := awaitResult(t, result); !errors.Is(err, runtime.ErrWorkspaceSideHeadsNotRead) {
		t.Fatalf("legacy clean answer = %v, want ErrWorkspaceSideHeadsNotRead", err)
	}

	result, work := readWorkspace(context.Background(), conn, time.Minute)
	request = p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head, SideHeads: true})
	if err := awaitResult(t, result); err != nil || work.Head != head || work.HoldsWork() {
		t.Fatalf("affirmed clean answer = %+v, %v", *work, err)
	}
}

func TestAnOlderShimsRefusalOfTheReadIsKnownByItsFrameAndAskedOnce(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	const budget = 5 * time.Minute
	result, _ := readWorkspace(context.Background(), conn, budget)
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	if request.ID == "" || request.Issue != "INFRA-945" || request.TimeoutMs != int(budget.Milliseconds()) || request.MergedHeads != nil {
		t.Fatalf("the shim received %+v, want the issue and the read's budget, and no merged head", request)
	}
	p.send(olderShimRefusal(request.ID))
	err := awaitResult(t, result)
	if !errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
		t.Fatalf("err = %v, want runtime.ErrShimCannotReadWorkspace", err)
	}
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Command != shimwire.TypeWorkspaceWork || refused.Claim != testClaim {
		t.Fatalf("err = %v, want a RefusedError of %s by %s", err, shimwire.TypeWorkspaceWork, testClaim)
	}
	if reason := runtime.RefusalReason(err); reason != "Unknown command: workspace-work" {
		t.Fatalf("the refusal carries %q, want Oh My Pi's words", reason)
	}
	if errors.Is(err, runtime.ErrPromptRefused) {
		t.Fatal("a refused workspace read reads as a refused prompt")
	}

	again, _ := readWorkspace(context.Background(), conn, budget)
	err = awaitReturn(t, again, "the second read did not return at once: it waits for an answer to a frame it sent again")
	if !errors.Is(err, runtime.ErrShimCannotReadWorkspace) || runtime.RefusalReason(err) != "Unknown command: workspace-work" {
		t.Fatalf("the second read = %v, want runtime.ErrShimCannotReadWorkspace with Oh My Pi's words", err)
	}
	writesNothingMore(t, p, conn)
	if reads := workspaceReads(t, p); reads != 1 {
		t.Fatalf("the shim read %d workspace-work frames, want 1: the connection asks a shim that cannot read only once", reads)
	}
}

type waitedOn struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func newWaitedOn(ctx context.Context) *waitedOn {
	return &waitedOn{Context: ctx, waiting: make(chan struct{})}
}

func (c *waitedOn) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func (c *waitedOn) await(t *testing.T) {
	t.Helper()
	select {
	case <-c.waiting:
	case <-time.After(wait):
		t.Fatal("the read did not wait on its context within the wait")
	}
}

func TestTwoReadsInFlightTogetherSendOneFrameUntilTheShimAnswers(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answer     func(id string) shimwire.Frame
		cannotRead bool
	}{
		{"an older shim's refusal in a response frame", func(id string) shimwire.Frame { return olderShimRefusal(id) }, true},
		{"the shim's refusal in its own result frame", func(id string) shimwire.Frame {
			return shimwire.WorkspaceWorkResult{ID: id, OK: false, Error: "jj: the working copy is stale"}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			conn := h.conn()
			firstCtx, secondCtx := newWaitedOn(context.Background()), newWaitedOn(context.Background())
			first, _ := readWorkspace(firstCtx, conn, time.Minute)
			firstCtx.await(t)
			second, got := readWorkspace(secondCtx, conn, time.Minute)
			secondCtx.await(t)
			request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
			writesNothingMore(t, p, conn)

			p.send(tc.answer(request.ID))
			if err := awaitResult(t, first); err == nil || errors.Is(err, runtime.ErrShimCannotReadWorkspace) != tc.cannotRead {
				t.Fatalf("the first read = %v, want a failed read that is runtime.ErrShimCannotReadWorkspace: %t", err, tc.cannotRead)
			}
			if tc.cannotRead {
				err := awaitReturn(t, second, "the second read did not return once the first was refused: it waits for an answer to a frame of its own")
				if !errors.Is(err, runtime.ErrShimCannotReadWorkspace) || runtime.RefusalReason(err) != "Unknown command: workspace-work" {
					t.Fatalf("the second read = %v, want runtime.ErrShimCannotReadWorkspace with Oh My Pi's words", err)
				}
				writesNothingMore(t, p, conn)
				if reads := workspaceReads(t, p); reads != 1 {
					t.Fatalf("the shim read %d workspace-work frames, want 1: a second read in flight asks a shim that cannot read again", reads)
				}
				return
			}
			want := answerRead(t, p)
			if err := awaitResult(t, second); err != nil || !reflect.DeepEqual(*got, want) {
				t.Fatalf("the second read = %+v, %v; want the shim's answer %+v", *got, err, want)
			}
			if reads := workspaceReads(t, p); reads != 2 {
				t.Fatalf("the shim read %d workspace-work frames, want 2", reads)
			}
		})
	}
}

func TestAReadThatWaitsForTheReadInFlightEndsWithItsContext(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	first, _ := readWorkspace(context.Background(), conn, time.Minute)
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	cancelled, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := newWaitedOn(cancelled)
	second, _ := readWorkspace(ctx, conn, time.Minute)
	ctx.await(t)
	cancel()
	err := awaitReturn(t, second, "the second read did not end with its caller's cancel")
	if !errors.Is(err, context.Canceled) || errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
		t.Fatalf("the second read = %v, want context.Canceled and not runtime.ErrShimCannotReadWorkspace", err)
	}
	writesNothingMore(t, p, conn)

	p.send(olderShimRefusal(request.ID))
	if err := awaitResult(t, first); !errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
		t.Fatalf("the first read = %v, want runtime.ErrShimCannotReadWorkspace", err)
	}
	if reads := workspaceReads(t, p); reads != 1 {
		t.Fatalf("the shim read %d workspace-work frames, want 1", reads)
	}
}

func TestARefusalInsideAWorkspaceWorkResultIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer shimwire.WorkspaceWorkResult
		failed func(err error) bool
	}{
		{"the shim's refusal", shimwire.WorkspaceWorkResult{OK: false, Error: "jj: the working copy is stale"}, func(err error) bool {
			var refused *RefusedError
			return errors.As(err, &refused) && refused.Reason == "jj: the working copy is stale"
		}},
		{"a malformed answer", shimwire.WorkspaceWorkResult{OK: true, Head: "not-a-commit"}, func(err error) bool {
			return errors.Is(err, shimwire.ErrMalformedFrame)
		}},
		{"a refusal that reports work", shimwire.WorkspaceWorkResult{OK: false, Error: "jj: the working copy is stale", Changed: true}, func(err error) bool {
			var refused *RefusedError
			return errors.Is(err, shimwire.ErrMalformedFrame) && !errors.As(err, &refused)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			conn := h.conn()
			result, _ := readWorkspace(context.Background(), conn, time.Minute)
			answer := tc.answer
			answer.ID = p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork).ID
			p.send(answer)
			err := awaitResult(t, result)
			if !tc.failed(err) || errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
				t.Fatalf("err = %v, want this row's failed read and not runtime.ErrShimCannotReadWorkspace", err)
			}

			again, got := readWorkspace(context.Background(), conn, time.Minute)
			want := answerRead(t, p)
			if err := awaitResult(t, again); err != nil || !reflect.DeepEqual(*got, want) {
				t.Fatalf("the second read = %+v, %v; want the shim's answer %+v", *got, err, want)
			}
			if reads := workspaceReads(t, p); reads != 2 {
				t.Fatalf("the shim read %d workspace-work frames, want 2", reads)
			}
		})
	}
}

func TestAShimThatStatesNoCapabilityIsStillRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connectWith(shimwire.Hello2{BootToken: testToken})
	result, got := readWorkspace(context.Background(), h.conn(), time.Minute)
	want := answerRead(t, p)
	if err := awaitResult(t, result); err != nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("the read = %+v, %v; want the shim's answer %+v", *got, err, want)
	}
}

func TestATimeoutOfTheReadIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rpcTimeout time.Duration
		read       func(conn *Conn) (result <-chan error, end func())
		failed     func(err error) bool
	}{
		{"the read's own bound", 50 * time.Millisecond, func(conn *Conn) (<-chan error, func()) {
			result, _ := readWorkspace(context.Background(), conn, 200*time.Millisecond)
			return result, func() {}
		}, func(err error) bool { return errors.Is(err, runtime.ErrNoAnswer) }},
		{"the caller's cancel", 0, func(conn *Conn) (<-chan error, func()) {
			ctx, cancel := context.WithCancel(context.Background())
			result, _ := readWorkspace(ctx, conn, time.Minute)
			return result, cancel
		}, func(err error) bool { return errors.Is(err, context.Canceled) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: tc.rpcTimeout})
			p := h.connect(testToken)
			conn := h.conn()
			result, end := tc.read(conn)
			p.expect(shimwire.TypeWorkspaceWork)
			end()
			err := awaitResult(t, result)
			if !tc.failed(err) || errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
				t.Fatalf("err = %v, want this row's failed read and not runtime.ErrShimCannotReadWorkspace", err)
			}

			again, got := readWorkspace(context.Background(), conn, wait)
			want := answerRead(t, p)
			if err := awaitResult(t, again); err != nil || !reflect.DeepEqual(*got, want) {
				t.Fatalf("the second read = %+v, %v; want the shim's answer %+v", *got, err, want)
			}
		})
	}
}

func TestTheCannotReadAnswerBelongsToItsConnection(t *testing.T) {
	h := startListener(t, harnessOptions{})
	first := h.connect(testToken)
	old := h.conn()
	result, _ := readWorkspace(context.Background(), old, time.Minute)
	first.send(olderShimRefusal(first.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork).ID))
	if err := awaitResult(t, result); !errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
		t.Fatalf("the first connection's read = %v, want runtime.ErrShimCannotReadWorkspace", err)
	}
	first.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Closed", event)
	}

	second := h.connect(testToken)
	conn := h.conn()
	if conn == old {
		t.Fatal("the reconnect did not replace the closed connection")
	}
	again, got := readWorkspace(context.Background(), conn, time.Minute)
	want := answerRead(t, second)
	if err := awaitResult(t, again); err != nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("the new connection's read = %+v, %v; want its shim's answer %+v", *got, err, want)
	}
	writesNothingMore(t, second, conn)
	if reads := workspaceReads(t, second); reads != 1 {
		t.Fatalf("the new connection's shim read %d workspace-work frames, want 1", reads)
	}
}

func TestTheFrameDecidesNotTheText(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answer     func(id string) shimwire.Frame
		cannotRead bool
	}{
		{"a result frame with Oh My Pi's words", func(id string) shimwire.Frame {
			return shimwire.WorkspaceWorkResult{ID: id, OK: false, Error: "Unknown command: workspace-work"}
		}, false},
		{"a response frame with other words", func(id string) shimwire.Frame {
			return shimwire.Response{ID: id, Command: shimwire.TypeWorkspaceWork, Success: false, Error: "Agent is busy"}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			conn := h.conn()
			result, _ := readWorkspace(context.Background(), conn, time.Minute)
			p.send(tc.answer(p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork).ID))
			err := awaitResult(t, result)
			if err == nil || errors.Is(err, runtime.ErrShimCannotReadWorkspace) != tc.cannotRead {
				t.Fatalf("err = %v, want a failed read that is runtime.ErrShimCannotReadWorkspace: %t", err, tc.cannotRead)
			}
			if frame, want := refusalFrame(err), tc.answer("").FrameType(); frame != want {
				t.Fatalf("the refusal names the frame %q, want %q, the one that carried it", frame, want)
			}

			again, _ := readWorkspace(context.Background(), conn, time.Minute)
			if tc.cannotRead {
				if err := awaitReturn(t, again, "the second read did not return at once"); !errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
					t.Fatalf("the second read = %v, want runtime.ErrShimCannotReadWorkspace", err)
				}
				writesNothingMore(t, p, conn)
				if reads := workspaceReads(t, p); reads != 1 {
					t.Fatalf("the shim read %d workspace-work frames, want 1", reads)
				}
				return
			}
			answerRead(t, p)
			if err := awaitResult(t, again); err != nil {
				t.Fatalf("the second read: %v", err)
			}
			if reads := workspaceReads(t, p); reads != 2 {
				t.Fatalf("the shim read %d workspace-work frames, want 2", reads)
			}
		})
	}
}

func TestWorkspaceWorkSendsTheMergedHeads(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	const budget = 5 * time.Minute
	heads := []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}

	over := make([]string, shimwire.MaxWorkspaceWorkMergedHeads+1)
	for i := range over {
		over[i] = fmt.Sprintf("%040x", i+1)
	}
	if _, err := h.conn().WorkspaceWork(context.Background(), "INFRA-945", budget, over); !errors.Is(err, shimwire.ErrMalformedFrame) {
		t.Fatalf("a read with %d merged heads = %v, want the frame's own refusal (bound %d)", len(over), err, shimwire.MaxWorkspaceWorkMergedHeads)
	}

	var work runtime.WorkspaceWork
	result := async(func() (err error) {
		work, err = h.conn().WorkspaceWork(context.Background(), "INFRA-945", budget, heads)
		return err
	})
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	if !slices.Equal(request.MergedHeads, heads) {
		t.Fatalf("the shim received merged heads %q, want %q: the frame over the bound reached it, or the heads were dropped", request.MergedHeads, heads)
	}
	commit := strings.Repeat("c", 40)
	p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: commit, Commits: []string{commit}, Count: 1})
	if err := awaitResult(t, result); err != nil {
		t.Fatal(err)
	}
	if work.Count != 1 || work.Head != commit {
		t.Fatalf("the read answered %+v, want the shim's one commit", work)
	}
}

func (h *harness) connectCounting() *peer {
	h.t.Helper()
	return h.connectWith(shimwire.Hello2{BootToken: testToken, ModelTotals: true})
}

func someTotals() shimwire.Totals {
	return shimwire.Totals{
		Read:     4,
		SetModel: "anthropic/claude-opus-5-5",
		Counts: []shimwire.ModelCount{
			{Model: "anthropic/claude-opus-5", Calls: 3},
			{Model: "anthropic/claude-opus-5-5", Calls: 41},
		},
		OutsideForm: 1,
	}
}

func readModelTotals(ctx context.Context, conn *Conn) (<-chan error, *runtime.LaunchTotals) {
	var got runtime.LaunchTotals
	return async(func() (err error) {
		got, err = conn.ModelTotals(ctx)
		return err
	}), &got
}

func TestAModelTotalsReadAnswersTheShimsTotals(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connectCounting()
	conn := h.conn()
	result, got := readModelTotals(context.Background(), conn)
	request := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	if request.ID == "" {
		t.Fatalf("the shim received %#v, want a request id", request)
	}
	totals := someTotals()
	p.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("ModelTotals: %v", err)
	}
	if got.Generation != testGeneration || !reflect.DeepEqual(got.Totals, totals) || got.ObservedAt.IsZero() || !got.StableSince.IsZero() {
		t.Fatalf("first ModelTotals = %#v, want the launch's totals with a reply time and no earlier proof", *got)
	}

	result, _ = readModelTotals(context.Background(), conn)
	request = p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	unnumbered := someTotals()
	unnumbered.Read = 0
	p.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &unnumbered})
	if err := awaitResult(t, result); !errors.Is(err, shimwire.ErrMalformedFrame) {
		t.Fatalf("ModelTotals answered by totals of read 0 = %v, want ErrMalformedFrame", err)
	}
}

func TestAModelTotalsBoundaryRequiresAnUninterruptedAnswerStream(t *testing.T) {
	beforeConnect := time.Now()
	h := startListener(t, harnessOptions{})
	p := h.connectCounting()
	conn := h.conn()
	first, _ := readModelTotals(t.Context(), conn)
	probe := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	initial := someTotals()
	p.send(shimwire.ModelTotalsResult{ID: probe.ID, OK: true, Totals: &initial})
	if err := awaitResult(t, first); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		before     time.Time
		interleave bool
		want       bool
	}{
		{name: "another response while the totals request waits", interleave: true},
		{name: "a connection opened after the fact", before: beforeConnect},
		{name: "all answers preceded the fact", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := tc.before
			if at.IsZero() {
				at = time.Now()
			}
			result, got := readModelTotals(t.Context(), conn)
			request := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
			if tc.interleave {
				p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"independent"}}`)})
				if answered, ok := h.next().(Answered); !ok || answered.Model != "independent" {
					t.Fatalf("the ordered model response was %+v, want independent", answered)
				}
			}
			later := time.Now()
			totals := someTotals()
			p.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
			if err := awaitResult(t, result); err != nil || got.Covers(at) != tc.want ||
				got.Generation != testGeneration || !reflect.DeepEqual(got.Totals, totals) {
				t.Fatalf("ModelTotals = %+v, %v, want the launch's totals with coverage at the fact time %t", got, err, tc.want)
			}
			if !got.Covers(later) {
				t.Fatal("the same reply did not cover a fact after the last model answer")
			}
			if got.Covers(time.Now()) {
				t.Fatal("the reply covered a fact that arrived after the sample")
			}
		})
	}
}

func TestAReconnectedWorkerNegotiatesBeforeItsFirstModelTotalsRead(t *testing.T) {
	h := startListener(t, harnessOptions{negotiateModelTotalsOnConnect: true})
	first := h.connectCounting()
	first.negotiate()
	if err := h.conn().Negotiate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := first.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := h.next(); got != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("first connection closed with %#v", got)
	}

	reconnected := h.connectCounting()
	reconnected.negotiate()
	conn := h.conn()
	if err := conn.Negotiate(t.Context()); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	result, got := readModelTotals(t.Context(), conn)
	request := reconnected.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	totals := someTotals()
	reconnected.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
	if err := awaitResult(t, result); err != nil || !got.Covers(at) ||
		got.Generation != testGeneration || !reflect.DeepEqual(got.Totals, totals) {
		t.Fatalf("first ModelTotals after reconnect = %+v, %v, want totals for the fact on generation %d", got, err, testGeneration)
	}
}

func TestAEarlyModelTotalsOnReconnectDoesNotInventCoverage(t *testing.T) {
	h := startListener(t, harnessOptions{negotiateModelTotalsOnConnect: true})
	first := h.connectCounting()
	first.negotiate()
	if err := h.conn().Negotiate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := first.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := h.next(); got != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("first connection closed with %#v", got)
	}

	reconnected := h.connectCounting()
	negotiate := reconnected.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	conn := h.conn()
	beforeReply := time.Now()
	result, got := readModelTotals(t.Context(), conn)
	request := reconnected.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	totals := someTotals()
	reconnected.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
	if err := awaitResult(t, result); err != nil || got.Generation != testGeneration ||
		!reflect.DeepEqual(got.Totals, totals) || got.ObservedAt.Before(beforeReply) ||
		!got.StableSince.IsZero() || got.Covers(beforeReply) {
		t.Fatalf("read while reconnect negotiation was held = %+v, %v, want exact launch totals without earlier coverage", got, err)
	}
	reconnected.send(shimwire.Response{ID: negotiate.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	if err := conn.Negotiate(t.Context()); err != nil {
		t.Fatal(err)
	}
	afterNegotiation := time.Now()
	result, got = readModelTotals(t.Context(), conn)
	request = reconnected.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	totals.Read++
	reconnected.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
	if err := awaitResult(t, result); err != nil || got.Generation != testGeneration ||
		!reflect.DeepEqual(got.Totals, totals) || !got.Covers(afterNegotiation) || got.Covers(beforeReply) {
		t.Fatalf("read after reconnect negotiation = %+v, %v, want exact launch totals covering only the later fact", got, err)
	}
}

func TestAReadOfAShimThatSaidNothingFailsAtOnce(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result, _ := readModelTotals(context.Background(), conn)
	err := awaitReturn(t, result, "the read waited for an answer from a shim that never offered one")
	if !errors.Is(err, ErrNoModelTotals) {
		t.Fatalf("ModelTotals of a shim that said nothing = %v, want ErrNoModelTotals", err)
	}
	if err := conn.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	p.expect(shimwire.TypeShutdown)
}

func TestAFinalTotalsFrameIsAnEventOfItsLaunch(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connectCounting()
	unnumbered := someTotals()
	unnumbered.Read = 0
	p.send(shimwire.ModelTotalsFinal{Totals: unnumbered})
	sentAt := time.Now()
	p.send(shimwire.ModelTotalsFinal{Totals: someTotals()})
	p.conn.Close()
	final := nextAs[FinalTotals](t, h)
	if final.Claim != testClaim || final.Generation != testGeneration || !reflect.DeepEqual(final.Totals, someTotals()) {
		t.Fatalf("final for %s launch %d = %+v, want %s launch %d with %+v", final.Claim, final.Generation,
			final.Totals, testClaim, testGeneration, someTotals())
	}
	if final.ObservedAt.Before(sentAt) || !final.StableSince.IsZero() {
		t.Fatalf("final received at %v, stable since %v, want receipt after %v and no earlier evidence on this stream",
			final.ObservedAt, final.StableSince, sentAt)
	}
	if got := h.next(); got != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event following the final = %#v, want closed", got)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
	logs := h.logs.Lines()
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "worker-stream: dropped a model_totals_final frame that is not valid") ||
		!strings.Contains(logs[0], "claim="+string(testClaim)) {
		t.Fatalf("logs = %q, want one line naming the claim of the frame that is not valid", logs)
	}
}

func TestARefusalOfTheReadIsARefusedError(t *testing.T) {
	for _, test := range []struct {
		name   string
		answer func(id string) shimwire.Frame
		reason string
	}{
		{name: "a peer that forwards it to its harness", reason: "Unknown command: model_totals",
			answer: func(id string) shimwire.Frame {
				return shimwire.Response{ID: id, Command: shimwire.TypeModelTotals, Success: false, Error: "Unknown command: model_totals"}
			}},
		{name: "the shim refuses it", reason: "get_state: no answer from the harness",
			answer: func(id string) shimwire.Frame {
				return shimwire.ModelTotalsResult{ID: id, OK: false, Error: "get_state: no answer from the harness"}
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connectCounting()
			result, _ := readModelTotals(context.Background(), h.conn())
			request := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
			p.send(test.answer(request.ID))
			err := awaitResult(t, result)
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Command != shimwire.TypeModelTotals {
				t.Fatalf("ModelTotals = %v, want a RefusedError of %s", err, shimwire.TypeModelTotals)
			}
			if reason := runtime.RefusalReason(err); reason != test.reason {
				t.Fatalf("the refusal carries %q, want %q", reason, test.reason)
			}
			if frame, want := refusalFrame(err), test.answer("").FrameType(); frame != want {
				t.Fatalf("the refusal names the frame %q, want %q, the one that carried it", frame, want)
			}
			if errors.Is(err, runtime.ErrPromptRefused) {
				t.Fatal("a refused read of the totals reads as a refused prompt")
			}
		})
	}
}

func pipeConn(t *testing.T, rpcTimeout time.Duration) (*Conn, net.Conn) {
	t.Helper()
	daemonEnd, shimEnd := net.Pipe()
	events := newEventQueue()
	t.Cleanup(func() {
		daemonEnd.Close()
		shimEnd.Close()
		events.close()
	})
	conn := newConn(daemonEnd, testClaim, testGeneration, rpcTimeout, slog.New(&logRecorder{}), events)
	conn.modelTotals = true
	return conn, shimEnd
}

type doneWatch struct {
	context.Context
	asked chan struct{}
	once  sync.Once
}

func newDoneWatch(ctx context.Context) *doneWatch {
	return &doneWatch{Context: ctx, asked: make(chan struct{})}
}

func (c *doneWatch) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}

func TestAModelTotalsReadEndsWithItsContextWhileItsSendIsBlocked(t *testing.T) {
	t.Run("another frame holds the writer", func(t *testing.T) {
		conn, shimEnd := pipeConn(t, time.Hour)
		prompt := shimwire.Prompt{ID: "delivery-1.a", DeliveryID: "delivery-1", Message: "verify #41"}
		written := async(func() error { return conn.write(prompt) })
		first := make([]byte, 1)
		if err := awaitReturn(t, async(func() error { _, err := io.ReadFull(shimEnd, first); return err }),
			"the prompt's write did not begin"); err != nil {
			t.Fatalf("read the prompt's first byte: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		waiting := newDoneWatch(ctx)
		result, _ := readModelTotals(waiting, conn)
		select {
		case <-waiting.asked:
		case <-time.After(wait):
			t.Fatal("the read did not wait on its context while the prompt held the writer")
		}
		cancel()
		err := awaitReturn(t, result, "the read did not return after its context ended")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ModelTotals after its context ended = %v, want context.Canceled", err)
		}

		shim := bufio.NewReader(shimEnd)
		var line string
		if err := awaitReturn(t, async(func() (err error) { line, err = shim.ReadString('\n'); return err }),
			"the rest of the prompt's line did not arrive"); err != nil {
			t.Fatalf("read the prompt's line: %v", err)
		}
		if err := awaitReturn(t, written, "the prompt's write did not return once its line was read"); err != nil {
			t.Fatalf("write the prompt: %v", err)
		}
		frame, err := shimwire.Decode([]byte(string(first) + line))
		if err != nil || !reflect.DeepEqual(frame, prompt) {
			t.Fatalf("the shim read %#v (%v), want the prompt %#v", frame, err, prompt)
		}
		conn.nc.Close()
		var tail []byte
		if err := awaitReturn(t, async(func() (err error) { tail, err = io.ReadAll(shim); return err }),
			"the shim's end did not reach the end of the stream"); err != nil {
			t.Fatalf("read after the prompt: %v", err)
		}
		if len(tail) != 0 {
			t.Fatalf("the shim read %q after the prompt, want no frame of the read", tail)
		}
	})
	t.Run("its own write is blocked", func(t *testing.T) {
		conn, shimEnd := pipeConn(t, time.Hour)
		ctx, cancel := context.WithCancel(context.Background())
		result, _ := readModelTotals(ctx, conn)
		first := make([]byte, 1)
		if err := awaitReturn(t, async(func() error { _, err := io.ReadFull(shimEnd, first); return err }),
			"the read's write did not begin"); err != nil {
			t.Fatalf("read the frame's first byte: %v", err)
		}
		cancel()
		err := awaitReturn(t, result, "the read did not return after its context ended")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ModelTotals after its context ended = %v, want context.Canceled", err)
		}
		var rest []byte
		if err := awaitReturn(t, async(func() (err error) { rest, err = io.ReadAll(shimEnd); return err }),
			"the connection stayed open after its write was cut"); err != nil {
			t.Fatalf("read after the cut: %v", err)
		}
		if read := string(first) + string(rest); strings.Contains(read, "\n") {
			t.Fatalf("the shim read %q, a whole line, from a write that was cut", read)
		}
	})
}

func TestAFrameWrittenOutsideARequestEndsAtTheRPCTimeout(t *testing.T) {
	conn, shimEnd := pipeConn(t, 50*time.Millisecond)
	err := awaitReturn(t, async(func() error { return conn.Shutdown(context.Background()) }),
		"the shutdown's write did not end at the RPC timeout")
	if !isClosed(err) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Shutdown to a shim that reads nothing = %v, want ErrClosed for the write's deadline", err)
	}
	if err := awaitReturn(t, async(func() error { _, err := io.ReadAll(shimEnd); return err }),
		"the connection stayed open after its write ran out"); err != nil {
		t.Fatalf("read after the shutdown's write ran out: %v", err)
	}
}

func TestALongRequestsBlockedWriteEndsAtTheRPCTimeout(t *testing.T) {
	conn, shimEnd := pipeConn(t, 50*time.Millisecond)
	conn.negotiated = true
	compact := async(func() error {
		return conn.Compact(context.Background(), "Write the summary as text.", time.Hour)
	})
	first := make([]byte, 1)
	if err := awaitReturn(t, async(func() error { _, err := io.ReadFull(shimEnd, first); return err }),
		"the compaction's write did not begin"); err != nil {
		t.Fatalf("read the compaction's first byte: %v", err)
	}
	shutdown := async(func() error { return conn.Shutdown(context.Background()) })
	err := awaitReturn(t, compact, "the compaction's write did not end at the RPC timeout")
	if !isClosed(err) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Compact blocked mid-write = %v, want ErrClosed for the write's deadline", err)
	}
	if err := awaitReturn(t, shutdown, "the shutdown did not return once the compaction's write ended"); !isClosed(err) {
		t.Fatalf("Shutdown behind the ended write = %v, want ErrClosed", err)
	}
}

func TestAPromptWhoseBoundEndsBeforeItsWriteIsNotUnanswered(t *testing.T) {
	conn, shimEnd := pipeConn(t, 2*time.Second)
	conn.negotiated = true
	async(func() error {
		return conn.Compact(context.Background(), "Write the summary as text.", time.Hour)
	})
	first := make([]byte, 1)
	if err := awaitReturn(t, async(func() error { _, err := io.ReadFull(shimEnd, first); return err }),
		"the compaction's write did not begin"); err != nil {
		t.Fatalf("read the compaction's first byte: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := awaitReturn(t, async(func() error { return conn.Prompt(ctx, runtime.NewSend("delivery-1"), "verify #41") }),
		"the prompt did not return once its context ended")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runtime.ErrPromptUnanswered) {
		t.Fatalf("Prompt whose context ended while it waited for the writer = %v, want the deadline and not runtime.ErrPromptUnanswered: no prompt was written", err)
	}
	if err := shimEnd.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatalf("set the shim's read deadline: %v", err)
	}
	rest, err := io.ReadAll(shimEnd)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read the rest of the stream = %v, want the read's own deadline", err)
	}
	handoff, prompt := `"`+shimwire.TypeHandoff+`"`, `"`+shimwire.TypePrompt+`"`
	if !strings.Contains(string(rest), handoff) || strings.Contains(string(rest), prompt) {
		t.Fatalf("the shim read %q after the compaction's first byte, want the rest of the handoff frame and no prompt frame", rest)
	}
}

func TestAModelTotalsReadIsNotEndedByTheRPCTimeout(t *testing.T) {
	h := startListener(t, harnessOptions{rpcTimeout: 50 * time.Millisecond})
	p := h.connectCounting()
	conn := h.conn()
	result, got := readModelTotals(context.Background(), conn)
	request := p.expect(shimwire.TypeModelTotals).(shimwire.ModelTotals)
	state := async(func() error { _, err := conn.GetState(context.Background()); return err })
	p.negotiate()
	if err := awaitResult(t, state); !errors.Is(err, runtime.ErrNoAnswer) {
		t.Fatalf("GetState with no answer = %v, want runtime.ErrNoAnswer", err)
	}
	afterTimeout := time.Now()
	totals := someTotals()
	p.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
	if err := awaitReturn(t, result, "the read did not return once the shim answered"); err != nil {
		t.Fatalf("ModelTotals answered after the RPC timeout ran out = %v, want the shim's totals", err)
	}
	if got.Generation != testGeneration || !reflect.DeepEqual(got.Totals, totals) || !got.Covers(afterTimeout) {
		t.Fatalf("ModelTotals = %#v, want generation %d and totals %#v covering %v after the RPC timeout", *got, testGeneration, totals, afterTimeout)
	}
}

func TestPromptClosedAfterItsFrameWasWritten(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	_, result := h.prompt(p, "delivery-1", "verify #41")
	p.conn.Close()
	err := awaitResult(t, result)
	if !errors.Is(err, ErrClosed) || !errors.Is(err, runtime.ErrPromptWritten) || errors.Is(err, runtime.ErrPromptUnanswered) {
		t.Fatalf("written prompt closed: %v; want ErrClosed and ErrPromptWritten, not ErrPromptUnanswered", err)
	}
}

func TestPromptClosedBeforeItsFrameIsNotWritten(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify")
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatal(err)
	}
	conn := h.conn()
	p.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	err := conn.Prompt(context.Background(), runtime.NewSend("delivery-2"), "test")
	if !errors.Is(err, ErrClosed) || errors.Is(err, runtime.ErrPromptWritten) {
		t.Fatalf("prompt after close: %v; want ErrClosed without ErrPromptWritten", err)
	}
}

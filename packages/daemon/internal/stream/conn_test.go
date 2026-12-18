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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// agentEndFrame is the frame that arrives chunked: the only worker frame whose size grows with
// the whole transcript (worker-rpc.ts:65-68).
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

// prompt runs Prompt against the peer through the negotiation it sends first, and returns the
// prompt frame the peer received and the channel Prompt's return lands on.
func (h *harness) prompt(p *peer, deliveryID, message string) (shimwire.Prompt, <-chan error) {
	h.t.Helper()
	conn := h.conn()
	result := async(func() error { _, err := conn.Prompt(context.Background(), deliveryID, message); return err })
	p.negotiate()
	return p.expect(shimwire.TypePrompt).(shimwire.Prompt), result
}

// The ack is Prompt's return: `{success:true}` returns nil, and the frame on the wire carries the
// delivery id, the message, and a request id of its own (worker-rpc.ts:452).
func TestPromptReturnsNilOnTheAck(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	frame, result := h.prompt(p, "delivery-1", "verify <#41> & report")
	if frame.DeliveryID != "delivery-1" || frame.Message != "verify <#41> & report" || frame.ID == "" {
		t.Fatalf("prompt frame = %#v", frame)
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

// `{success:false}` is a refusal: the connection is fine and the agent said no.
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

// The connection closing before OMP answers is a transport error, never an ack and never a
// refusal.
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
	// And after the close, at once, with nothing written.
	if event := h.next(); event != (Closed{Claim: testClaim}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	if _, err := conn.Prompt(context.Background(), "delivery-2", "again"); !isClosed(err) {
		t.Fatalf("Prompt on a closed connection = %v, want ErrClosed", err)
	}
}

func TestPromptHonoursItsContextAndTheRPCTimeout(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	ctx, cancel := context.WithCancel(context.Background())
	result := async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err })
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
	// The peer answers nothing, so the negotiation ahead of the prompt is what runs out, and no
	// prompt frame was written.
	err := awaitResult(t, async(func() error { _, err := quiet.Prompt(context.Background(), "delivery-1", "verify #41"); return err }))
	if !errors.Is(err, runtime.ErrNoAnswer) || errors.Is(err, runtime.ErrPromptUnanswered) {
		t.Fatalf("Prompt whose negotiation got no answer = %v, want runtime.ErrNoAnswer and not runtime.ErrPromptUnanswered: no prompt was written", err)
	}
}

// The supervisor charges a prompt the agent refused and an adoption the shim refused, and
// re-sends at no charge what the transport lost, telling them apart by runtime.ErrPromptRefused
// and runtime.ErrAdoptRefused alone (LEGION-60, INFRA-1480). So a refusal is the sentinel of the
// command it refused and of no other: OMP's `{success:false}` for the prompt itself is
// ErrPromptRefused, the shim's `ok:false` for the adoption — and the refusal an older shim's
// forwarding of that frame earns from OMP, which does not know the command — is ErrAdoptRefused,
// and a refused negotiation, a refused get_state, a close, the RPC timeout and the caller's own
// deadline are neither.
func TestEachRefusalIsOnlyTheSentinelOfTheCommandItRefused(t *testing.T) {
	// sentinels is every runtime error the supervisor splits a failed send on: a row is the one
	// it names and none of the rest, so a match widened to every refusal fails here.
	sentinels := []struct {
		name string
		err  error
	}{
		{"runtime.ErrPromptRefused", runtime.ErrPromptRefused},
		{"runtime.ErrAdoptRefused", runtime.ErrAdoptRefused},
	}
	identity := runtime.GitIdentity{Name: "legion-bot", Email: "bot@legion.dev"}
	const staleLock = "Command failed (exit 1): jj metaedit: git lock /w/.git/index.lock was last written 31m ago"
	var refusal *RefusedError
	for _, test := range []struct {
		name       string
		rpcTimeout time.Duration
		// drive answers (or does not) whatever the connection sent, and returns the error the
		// call under test returned.
		drive func(h *harness, p *peer) error
		// isCase is the failure the case exists to produce, so no row passes by producing
		// another.
		isCase func(error) bool
		// sentinel is the one error of sentinels this failure is, nil for a failure that is none
		// of them, and reason the words the far side refused with — carried to the supervisor's
		// log (Oh My Pi's, the shim's), never read to decide.
		sentinel error
		reason   string
	}{
		{name: "OMP refuses the prompt", sentinel: runtime.ErrPromptRefused, reason: "Agent is busy",
			drive: func(h *harness, p *peer) error {
				frame, result := h.prompt(p, "delivery-1", "verify #41")
				p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool { return errors.As(err, &refusal) && refusal.Command == shimwire.TypePrompt },
		},
		{name: "the shim refuses the adoption", sentinel: runtime.ErrAdoptRefused, reason: staleLock,
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error {
					return conn.AdoptWorkingCopy(context.Background(), identity, "", time.Second)
				})
				request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
				p.send(shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: false, Error: staleLock})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.As(err, &refusal) && refusal.Command == shimwire.TypeAdoptWorkingCopy
			},
		},
		{name: "an older shim forwards the adoption and OMP refuses the command it does not know",
			sentinel: runtime.ErrAdoptRefused, reason: "Unknown command: adopt-working-copy",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error {
					return conn.AdoptWorkingCopy(context.Background(), identity, "", time.Second)
				})
				request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
				p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeAdoptWorkingCopy,
					Success: false, Error: "Unknown command: adopt-working-copy"})
				return awaitResult(h.t, result)
			},
			isCase: func(err error) bool {
				return errors.As(err, &refusal) && refusal.Command == shimwire.TypeAdoptWorkingCopy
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
		{name: "the connection closes under the adoption",
			drive: func(h *harness, p *peer) error {
				conn := h.conn()
				result := async(func() error {
					return conn.AdoptWorkingCopy(context.Background(), identity, "", time.Second)
				})
				p.expect(shimwire.TypeAdoptWorkingCopy)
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
				result := async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err })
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
				result := async(func() error { _, err := conn.Prompt(context.Background(), "delivery-1", "verify #41"); return err })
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
			// The far side's own words reach the supervisor for its log: Oh My Pi's, beside the
			// outcome minted from the refusal's code, and the shim's, which name the stale lock the
			// adoption failed on.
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
	if _, err := h.conn().Prompt(context.Background(), "", "verify #41"); err == nil {
		t.Fatal("Prompt sent a prompt with no delivery id, which the shim cannot dedupe")
	}
}

// The turn facts are events, in wire order, and the ack is not one of them: an acked prompt,
// then OMP's agent_start, the tool call it makes, and its agent_end, then the close, is exactly
// Hello, TurnStart, ToolStep, TurnEnd, Closed (F4, B4).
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
		// The length and the fingerprint of what the frame carried, and no argument text at all:
		// `{"command":"echo hi"}` is 21 bytes, and the first eight of its SHA-256 are this.
		ToolStep{Claim: testClaim, Tool: "bash", CallID: "toolu_turn1_0",
			ArgsBytes: 21, ArgsHash: "1eab1ef18bb109ae", ConnSequence: conn.Sequence()},
		TurnEnd{Claim: testClaim},
		Closed{Claim: testClaim},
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

// The end of a tool call is one event too, carrying the call id its start carried and no
// arguments: the frame repeats none, and pairing the two is the supervisor's work. A frame this
// package still models nothing of — a message update, an error — is dropped here as before.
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
	if got := h.next(); got != (Closed{Claim: testClaim}) {
		t.Fatalf("event after the unmodelled frame = %#v, want the close: that frame is no event", got)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

// Oh My Pi's message_end names the model that answered under message.provider and
// message.model, also after a fallback moved the turn to another model: that frame becomes one
// Answered event, at the generation the connection's hello was registered for. A user's message
// and a message no model wrote (`<synthetic>`) name no model that answered, and push nothing.
func TestAMessageEndNamesTheModelThatAnswered(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"user","content":"implement the plan"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"<synthetic>"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":""}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"second-model"}}`)})
	p.conn.Close()
	want := Answered{Claim: testClaim, Provider: "second", Model: "second-model", Generation: testGeneration}
	if got := h.next(); !reflect.DeepEqual(got, want) {
		t.Fatalf("event = %#v, want %#v: the user's and the synthetic message name no model that answered", got, want)
	}
	if got := h.next(); got != (Closed{Claim: testClaim}) {
		t.Fatalf("event after the answer = %#v, want the close", got)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

// A provider or a model holding U+0000 names no model any store can keep: PostgreSQL's text and
// jsonb refuse that character, and the model an answer names is written into the record of the
// step it served. A model did answer, so such a frame is an Answered that names no model, which
// leaves no earlier model the last; the stream says so in one line naming the claim and the field,
// never the text, and the next answer is read as before.
func TestAMessageEndNamingAModelNoStoreTakesAnswersWithNoModel(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"first","model":"first-model"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"secret\u0000model"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"secret\u0000provider","model":"second-model"}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"second-model"}}`)})
	p.conn.Close()
	for _, want := range []Event{
		Answered{Claim: testClaim, Provider: "first", Model: "first-model", Generation: testGeneration},
		Answered{Claim: testClaim, Generation: testGeneration},
		Answered{Claim: testClaim, Generation: testGeneration},
		Answered{Claim: testClaim, Provider: "second", Model: "second-model", Generation: testGeneration},
		Closed{Claim: testClaim},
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

// An extension of the worker's Oh My Pi failing — the Legion plugin's session_start without the
// daemon it needs, say — leaves the agent running without what that extension gives it, and Oh My
// Pi says so only on its RPC stream: the daemon logs it, naming the claim, and emits no event.
func TestAWorkersExtensionErrorIsLogged(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	p.send(shimwire.Raw{Type: "extension_error", JSON: json.RawMessage(`{"type":"extension_error","extensionPath":"/opt/legion/pi-legion/dist/legion.js","event":"session_start","error":"LEGION_DAEMON_URL is required for Legion"}`)})
	p.conn.Close()
	for _, want := range []Event{Hello{Claim: testClaim, Generation: testGeneration}, Closed{Claim: testClaim}} {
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

// Only the shim's replay of a start it already observed carries the delivery id
// (worker-shim.ts:365), and the event carries it exactly when the frame did.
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

// Oh My Pi's prompt_result names the `prompt` command's own request id, which Prompt builds from
// the delivery id (promptDelivery): that is how the event names the delivery an agent_end never
// could, and the launch its connection's hello named, which tells a result of a dead process's
// prompt from one of the relaunched process's under the same id. A result for a request no prompt
// of this daemon's sent names no delivery and is dropped, as every other line the daemon does not
// supervise on is.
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
		TurnEnd{Claim: testClaim},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", AgentInvoked: true, Status: "completed", Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", AgentInvoked: true, Status: "aborted", Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", AgentInvoked: true, Generation: testGeneration},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", Error: "no model", Outcome: runtime.OutcomeNoTurnRun, Generation: testGeneration},
	}
	for _, want := range want {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
}

// A turn whose provider request ran out of retries ends with a prompt_result Oh My Pi writes in
// full: `status: "error"` and an error object of its PromptError, not a string. The line here is
// the pinned binary's own shape, written verbatim rather than through the Go frame, so this test
// reads what Oh My Pi writes however this package models it. The daemon must take it: a result
// it drops is a prompt the supervisor waits on for the life of the process, and the next task
// for that claim is refused as pending behind it. So the result reaches the supervisor whole —
// the message and the members a later decision reads, never the message parsed — and the
// connection takes the next delivery.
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
		TurnEnd{Claim: testClaim},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", AgentInvoked: true, Status: "error", Error: "429 Too Many Requests",
			Retryable: true, HTTPStatus: 429, Provider: "anthropic", Model: "claude-opus-4-5", Generation: testGeneration},
	} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}

	// The connection negotiated its protocol on the first prompt, so the next delivery is a
	// prompt frame and nothing else.
	next := async(func() error {
		_, err := h.conn().Prompt(context.Background(), "delivery-2", "test the change")
		return err
	})
	second := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	p.send(shimwire.Response{ID: second.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, next); err != nil {
		t.Fatalf("the delivery after the failed turn: %v", err)
	}
}

// The Claude Code bridge names its turn report's sequence on the prompt_result it writes, and the
// supervisor orders the result against the claim's other reports by it, so the event carries it
// as written; a result that names none, as every Oh My Pi result does, carries 0 (the tests
// above).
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
		TurnEnd{Claim: testClaim},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", AgentInvoked: true, Status: "completed", TurnSequence: 7, Generation: testGeneration},
	} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
}

// Oh My Pi's class of a failure reaches the supervisor with the rest of the error object: a
// gateway relays OpenAI's cyber-policy refusal as a 503, which on its status alone is "not now",
// and only the code says that sending the same content again is refused again (supervise's
// classifyProviderError). The line is the shape Oh My Pi's promptError writes, verbatim.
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
		TurnEnd{Claim: testClaim},
		PromptResult{Claim: testClaim, DeliveryID: "delivery-1", AgentInvoked: true, Status: "error", Error: "503 cyber_policy: synthetic refusal text",
			HTTPStatus: 503, Provider: "openai", Model: "gpt-5.5", Code: "cyber_policy", Generation: testGeneration},
	} {
		if got := h.next(); got != want {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	}
}

// An agent_start can precede the ack of the prompt that caused it; the event is emitted when
// the frame arrives, and Prompt still returns on the ack (worker-rpc.test.ts:349-365).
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

// OMP can refuse a prompt after acknowledging it — "Agent is busy" once it finds a turn it did
// not start (worker-rpc.ts:359-368). The ack already returned, so the refusal is an event:
// exactly one, naming the delivery the refused request carried.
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
	// The same refusal again is no longer late for anything.
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
	p.conn.Close()
	want := []Event{
		TurnStart{Claim: testClaim},
		LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", Error: "Agent is busy", Outcome: runtime.OutcomeUnrecognised,
			ConnSequence: conn.Sequence(), Request: frame.ID},
		Closed{Claim: testClaim},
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

// A refusal that belongs to no acknowledged prompt this connection sent — an id no prompt carried,
// a prompt whose turn already ended (worker-rpc.test.ts:320-347), or one a later prompt
// superseded — reverses nothing: no event, one log line.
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
			async(func() error { _, err := conn.Prompt(context.Background(), "delivery-2", "verify #42"); return err })
			p.expect(shimwire.TypePrompt) // left unanswered: the connection closes under it
			return p, first.ID
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p, id := test.drive(h, h.connect(testToken))
			p.send(refusal(id))
			p.conn.Close()
			if event := h.next(); event != (Closed{Claim: testClaim}) {
				t.Fatalf("event = %#v, want only Closed", event)
			}
			logs := h.logs.Lines()
			if len(logs) != 1 || !strings.HasPrefix(logs[0], "worker-stream: refusal for a prompt request this connection is not waiting on") {
				t.Fatalf("logs = %q, want one line for the unattributable refusal", logs)
			}
		})
	}
}

// busyRefusalOf is Oh My Pi's busy refusal of the prompt request id, with code session_busy.
func busyRefusalOf(id string) shimwire.Response {
	return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: false, Error: ompBusySentence,
		Code: shimwire.CodeSessionBusy}
}

// runOut sends a prompt of deliveryID over the harness's connection and lets its wait run out once
// the peer has read its frame: the stand-in of the send's deadline passes at that fact
// (testwait.StandInDeadline), so the frame went out whole and no answer came. negotiate answers the
// negotiation a connection's first request sends ahead of it. It answers the frame the peer read.
func (h *harness) runOut(p *peer, deliveryID string, negotiate bool) shimwire.Prompt {
	h.t.Helper()
	conn := h.conn()
	ctx, pass, cancel := testwait.StandInDeadline(context.Background())
	defer cancel()
	result := async(func() error { _, err := conn.Prompt(ctx, deliveryID, "verify #41"); return err })
	if negotiate {
		p.negotiate()
	}
	frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	pass(nil)
	if err := awaitResult(h.t, result); !errors.Is(err, runtime.ErrPromptUnanswered) {
		h.t.Fatalf("Prompt whose wait ran out after its frame was written = %v, want runtime.ErrPromptUnanswered", err)
	}
	return frame
}

// wantEvents fails at the first event the listener hands on that is not the one wanted next.
func (h *harness) wantEvents(want ...Event) {
	h.t.Helper()
	for i, w := range want {
		if got := h.next(); got != w {
			h.t.Fatalf("event %d = %#v, want %#v (in all, %#v)", i, got, w, want)
		}
	}
}

// countLines is how many of the lines the listener logged begin with prefix.
func (h *harness) countLines(prefix string) int {
	n := 0
	for _, line := range h.logs.Lines() {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// nextQueued is the next event conn's own queue hands on, failing the test when none comes within
// the wait: a connection over a pipe, which no listener drains.
func nextQueued(t *testing.T, conn *Conn) Event {
	t.Helper()
	select {
	case event := <-conn.events.out:
		return event
	case <-time.After(wait):
		t.Fatal("no event within the wait")
		return nil
	}
}

// A prompt whose wait runs out after its frame was written can still be run by Oh My Pi, which
// parks a client's prompt behind a run the agent started itself, and can still be refused by it.
// The connection keeps the request id of the last such prompt, as it keeps the last acknowledged
// one's, and a refusal of it is pushed once, as a late refusal of that prompt's delivery. A second
// refusal of the same request, and a refusal of a request a later prompt took the place of, push
// nothing. The end of the agent's own run does not clear it, and a late success makes
// that request the connection's acknowledged prompt. An answer that races the wait's end is one of
// the two: the call's answer, or the wait's end and one late refusal. A prompt that ended any
// other way — its context cancelled, its connection closed, its write failed, its negotiation run
// out — keeps no such request, and a refusal of it pushes nothing.
func TestARefusalOfAPromptWhoseWaitRanOutIsOneLateRefusal(t *testing.T) {
	const (
		afterWait  = "worker-stream: prompt refused after its wait ran out"
		notWaiting = "worker-stream: refusal for a prompt request this connection is not waiting on"
	)
	late := func(conn *Conn, requestID string) Event {
		return LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", Error: ompBusySentence,
			Outcome: runtime.OutcomeAgentBusy, Request: requestID, ConnSequence: conn.Sequence()}
	}
	// laterPrompt sends a second prompt of delivery over the connection and has the peer
	// acknowledge it.
	laterPrompt := func(t *testing.T, h *harness, p *peer, delivery string) shimwire.Prompt {
		t.Helper()
		conn := h.conn()
		result := async(func() error { _, err := conn.Prompt(context.Background(), delivery, "verify #42"); return err })
		second := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
		p.send(shimwire.Response{ID: second.ID, Command: shimwire.TypePrompt, Success: true})
		if err := awaitResult(t, result); err != nil {
			t.Fatalf("the later prompt = %v, want its acknowledgement", err)
		}
		return second
	}

	t.Run("after the wait", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		conn := h.conn()
		frame := h.runOut(p, "delivery-1", true)

		p.send(busyRefusalOf(frame.ID))
		p.conn.Close()

		h.wantEvents(late(conn, frame.ID), Closed{Claim: testClaim})
		if n := h.countLines(afterWait); n != 1 {
			t.Fatalf("logged %d lines %q (%q), want one", n, afterWait, h.logs.Lines())
		}
		if n := h.countLines(notWaiting); n != 0 {
			t.Fatalf("logged %d lines %q, want none: the refusal names the prompt whose wait ran out", n, notWaiting)
		}
	})

	t.Run("again", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		conn := h.conn()
		frame := h.runOut(p, "delivery-1", true)

		p.send(busyRefusalOf(frame.ID))
		p.send(busyRefusalOf(frame.ID))
		p.conn.Close()

		h.wantEvents(late(conn, frame.ID), Closed{Claim: testClaim})
		if rest := h.stop(); len(rest) != 0 {
			t.Fatalf("further events = %#v, want none: the second refusal of the request is no longer late for anything", rest)
		}
		if n := h.countLines(notWaiting); n != 1 {
			t.Fatalf("logged %d lines %q, want one, for the second refusal", n, notWaiting)
		}
	})

	t.Run("after a later prompt", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		frame := h.runOut(p, "delivery-1", true)
		laterPrompt(t, h, p, "delivery-2")

		p.send(busyRefusalOf(frame.ID))
		p.conn.Close()

		h.wantEvents(Closed{Claim: testClaim})
		if n := h.countLines(notWaiting); n != 1 {
			t.Fatalf("logged %d lines %q, want one: a later prompt took the request's place", n, notWaiting)
		}
	})

	t.Run("after the agent's own run ends", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		conn := h.conn()
		frame := h.runOut(p, "delivery-1", true)

		p.send(shimwire.AgentEnd{})
		p.send(busyRefusalOf(frame.ID))
		p.conn.Close()

		h.wantEvents(TurnEnd{Claim: testClaim}, late(conn, frame.ID), Closed{Claim: testClaim})
	})

	t.Run("after a late acknowledgement", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		conn := h.conn()
		frame := h.runOut(p, "delivery-1", true)

		p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
		p.send(busyRefusalOf(frame.ID))
		p.conn.Close()

		h.wantEvents(late(conn, frame.ID), Closed{Claim: testClaim})
		if rest := h.stop(); len(rest) != 0 {
			t.Fatalf("further events = %#v, want the one late refusal", rest)
		}
	})

	t.Run("a later request of the same delivery", func(t *testing.T) {
		h := startListener(t, harnessOptions{})
		p := h.connect(testToken)
		frame := h.runOut(p, "delivery-1", true)
		if second := laterPrompt(t, h, p, "delivery-1"); second.ID == frame.ID {
			t.Fatalf("the later prompt of the same delivery went under the request id %s again: this test proves nothing", second.ID)
		}

		p.send(busyRefusalOf(frame.ID))
		p.conn.Close()

		h.wantEvents(Closed{Claim: testClaim})
	})

	t.Run("an answer that races the deadline", func(t *testing.T) {
		for range 10 {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			conn := h.conn()
			ctx, pass, cancel := testwait.StandInDeadline(context.Background())
			result := async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err })
			p.negotiate()
			frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
			passed := async(func() error { pass(nil); return nil })
			p.send(busyRefusalOf(frame.ID))
			awaitResult(t, passed)
			err := awaitResult(t, result)
			cancel()
			p.conn.Close()
			var refused *RefusedError
			switch {
			case errors.As(err, &refused):
				h.wantEvents(Closed{Claim: testClaim})
			case errors.Is(err, runtime.ErrPromptUnanswered):
				h.wantEvents(late(conn, frame.ID), Closed{Claim: testClaim})
			default:
				t.Fatalf("Prompt whose answer raced its wait's end = %v, want its refusal or runtime.ErrPromptUnanswered", err)
			}
			if rest := h.stop(); len(rest) != 0 {
				t.Fatalf("further events = %#v, want none: the answer is one of the two", rest)
			}
		}
	})

	t.Run("no slot", func(t *testing.T) {
		t.Run("a cancelled context", func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			conn := h.conn()
			ctx, cancel := context.WithCancel(context.Background())
			result := async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err })
			p.negotiate()
			frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
			cancel()
			if err := awaitResult(t, result); !errors.Is(err, context.Canceled) || errors.Is(err, runtime.ErrPromptUnanswered) {
				t.Fatalf("Prompt whose context was cancelled = %v, want context.Canceled and not runtime.ErrPromptUnanswered", err)
			}

			p.send(busyRefusalOf(frame.ID))
			p.conn.Close()

			h.wantEvents(Closed{Claim: testClaim})
			if n := h.countLines(notWaiting); n != 1 {
				t.Fatalf("logged %d lines %q, want one", n, notWaiting)
			}
		})

		t.Run("the connection closed", func(t *testing.T) {
			conn, shimEnd := pipeConn(t, time.Hour)
			conn.negotiated = true
			lines := make(chan string, 1)
			go func() {
				line, _ := bufio.NewReader(shimEnd).ReadString('\n')
				lines <- line
			}()
			result := async(func() error { _, err := conn.Prompt(context.Background(), "delivery-1", "verify #41"); return err })
			var frame struct {
				ID string `json:"id"`
			}
			select {
			case line := <-lines:
				if err := json.Unmarshal([]byte(line), &frame); err != nil || frame.ID == "" {
					t.Fatalf("the shim read %q (%v), want the prompt's frame", line, err)
				}
			case <-time.After(wait):
				t.Fatal("the prompt's frame did not reach the shim")
			}
			conn.finish() // the reader's end, as at the connection's close
			if err := awaitResult(t, result); !isClosed(err) || errors.Is(err, runtime.ErrPromptUnanswered) {
				t.Fatalf("Prompt whose connection closed = %v, want ErrClosed and not runtime.ErrPromptUnanswered", err)
			}

			conn.dispatch(busyRefusalOf(frame.ID))
			conn.dispatch(shimwire.AgentEnd{})

			if event := nextQueued(t, conn); event != (TurnEnd{Claim: testClaim}) {
				t.Fatalf("event = %#v, want the turn's end alone: the refusal names no prompt the connection keeps", event)
			}
		})

		t.Run("a failed write", func(t *testing.T) {
			conn, shimEnd := pipeConn(t, time.Hour)
			conn.negotiated = true
			ctx, pass, cancel := testwait.StandInDeadline(context.Background())
			defer cancel()
			result := async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err })
			// The shim reads the frame up to its closing brace and no further, so the write
			// waits on its last byte.
			read := make(chan []byte, 1)
			go func() {
				var got []byte
				b := make([]byte, 1)
				for !json.Valid(got) {
					if _, err := shimEnd.Read(b); err != nil {
						break
					}
					got = append(got, b[0])
				}
				read <- got
			}()
			var frame struct {
				ID string `json:"id"`
			}
			select {
			case got := <-read:
				if err := json.Unmarshal(got, &frame); err != nil || frame.ID == "" {
					t.Fatalf("the shim read %q (%v), want the prompt's frame but its line end", got, err)
				}
			case <-time.After(wait):
				t.Fatal("the prompt's frame did not reach the shim")
			}
			pass(nil) // the send's deadline passes with its write still waiting on the shim
			if err := awaitResult(t, result); !isClosed(err) || errors.Is(err, runtime.ErrPromptUnanswered) {
				t.Fatalf("Prompt whose write failed = %v, want ErrClosed and not runtime.ErrPromptUnanswered", err)
			}

			conn.dispatch(busyRefusalOf(frame.ID))
			conn.dispatch(shimwire.AgentEnd{})

			if event := nextQueued(t, conn); event != (TurnEnd{Claim: testClaim}) {
				t.Fatalf("event = %#v, want the turn's end alone: the refusal names no prompt the connection keeps", event)
			}
		})

		t.Run("a negotiation that runs out", func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			p := h.connect(testToken)
			conn := h.conn()
			ctx, pass, cancel := testwait.StandInDeadline(context.Background())
			defer cancel()
			result := async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err })
			request := p.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
			pass(nil)
			if err := awaitResult(t, result); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runtime.ErrPromptUnanswered) {
				t.Fatalf("Prompt whose negotiation ran out = %v, want its deadline and not runtime.ErrPromptUnanswered: no prompt was written", err)
			}

			p.send(busyRefusalOf(request.ID))
			p.conn.Close()

			h.wantEvents(Closed{Claim: testClaim})
			for _, line := range p.lines() {
				if strings.Contains(line, `"`+shimwire.TypePrompt+`"`) {
					t.Fatalf("the daemon wrote %s, want no prompt frame behind a negotiation that ran out", line)
				}
			}
			if n := h.countLines(notWaiting); n != 1 {
				t.Fatalf("logged %d lines %q, want one", n, notWaiting)
			}
		})
	})
}

// A refusal OMP gave while no daemon was connected is replayed from the shim's backlog on the next
// connection — after a reconnect, or on a restarted daemon — which never sent that request. The
// request id carries the delivery its prompt named, so the refusal still names it: whether it
// still matters is the claim's to judge, against the prompt that set its read mark.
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
	if event := h.next(); event != (Closed{Claim: testClaim}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	replacement := h.connect(testToken)
	replaced := h.conn()
	replacement.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: false, Error: "Agent is busy"})
	replacement.conn.Close()
	want := []Event{
		LateRefusal{Claim: testClaim, DeliveryID: "delivery-1", Error: "Agent is busy", Outcome: runtime.OutcomeUnrecognised,
			Replayed: true, ConnSequence: replaced.Sequence(), Request: frame.ID},
		Closed{Claim: testClaim},
	}
	var got []Event
	for range want {
		got = append(got, h.next())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
	// The listener numbers connections in the order it registers them, which is how the supervisor
	// tells a connection newer than the one it sent through.
	if first.Sequence() == 0 || replaced.Sequence() <= first.Sequence() {
		t.Fatalf("sequences: first %d, replacement %d; want the replacement's larger", first.Sequence(), replaced.Sequence())
	}
}

// rpc_chunk sequences between whole frames reassemble through shimwire and dispatch exactly as
// a plain line would: a chunked agent_end ends the turn, a chunked response answers its request.
// It runs in a testing/synctest bubble over an in-memory connection (paneBubble): the daemon reads
// and joins megabytes here, for as long as the machine takes.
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
		// A get_state answer too large for one line: padded data, chunked like any other frame.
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
		want := []Event{TurnStart{Claim: testClaim}, TurnEnd{Claim: testClaim}, TurnStart{Claim: testClaim}, TurnEnd{Claim: testClaim}}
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

// A whole frame arriving mid-sequence means the sender abandoned it: the sequence is dropped
// and logged, never joined to what follows, and the whole frame is still read
// (worker-rpc.ts:348-349).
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
	if event := h.next(); event != (TurnEnd{Claim: testClaim}) {
		t.Fatalf("event = %#v, want the plain agent_end's TurnEnd and nothing from the dropped sequence", event)
	}
	logs := h.logs.Lines()
	if len(logs) == 0 || !strings.Contains(logs[0], "abandoned after 2 of") {
		t.Fatalf("logs = %q, want the abandoned sequence named first", logs)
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

// An answer that does not say whether a turn is running is not "idle": the daemon's restart
// decision hangs on it, so it is an error rather than a guess (worker-rpc.ts:476-485).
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

// Negotiation is protocol v2, sent once per connection — before the first request OMP answers,
// so every holder of a runtime.Conn gets a negotiated stream without asking for it.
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
	result = async(func() error { _, err := conn.Prompt(context.Background(), "delivery-1", "verify #41"); return err })
	frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt) // no second negotiate_protocol first
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
}

func TestANegotiationOMPRefusesFailsTheRequestBehindIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result := async(func() error { _, err := conn.Prompt(context.Background(), "delivery-1", "verify #41"); return err })
	request := p.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeNegotiateProtocol, Success: false, Error: "unsupported"})
	err := awaitResult(t, result)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Command != shimwire.TypeNegotiateProtocol {
		t.Fatalf("Prompt behind a refused negotiation = %v, want its RefusedError", err)
	}
	// Not negotiated, so the next request negotiates again.
	result = async(func() error { _, err := conn.Prompt(context.Background(), "delivery-1", "verify #41"); return err })
	p.negotiate()
	frame := p.expect(shimwire.TypePrompt).(shimwire.Prompt)
	p.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("Prompt after a successful negotiation: %v", err)
	}
}

// A response to the wrong command is not an answer the request can use.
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

// Shutdown is a frame the shim answers itself by closing OMP's stdin; nothing comes back.
func TestShutdownWritesTheFrame(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	if err := conn.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	p.expect(shimwire.TypeShutdown)
	p.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	if err := conn.Shutdown(context.Background()); !isClosed(err) {
		t.Fatalf("Shutdown on a closed connection = %v, want ErrClosed", err)
	}
}

func TestAdoptWorkingCopyAsksTheShimAndReadsItsResult(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	identity := runtime.GitIdentity{Name: "legion-bot", Email: "bot@legion.dev"}

	result := async(func() error { return conn.AdoptWorkingCopy(context.Background(), identity, "", 3*time.Second) })
	request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
	if request.JJUser != "legion-bot" || request.JJEmail != "bot@legion.dev" || request.TimeoutMs != 3000 || request.ID == "" {
		t.Fatalf("adopt-working-copy frame = %#v", request)
	}
	p.send(shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("AdoptWorkingCopy: %v", err)
	}

	result = async(func() error { return conn.AdoptWorkingCopy(context.Background(), identity, "", 3*time.Second) })
	request = p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
	p.send(shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: false, Error: "jj metaedit exited 1"})
	err := awaitResult(t, result)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Reason != "jj metaedit exited 1" {
		t.Fatalf("AdoptWorkingCopy = %v, want a RefusedError carrying the shim's error", err)
	}

	if err := conn.AdoptWorkingCopy(context.Background(), runtime.GitIdentity{}, "", time.Second); err == nil {
		t.Fatal("AdoptWorkingCopy sent a frame with no identity")
	}
	if err := conn.AdoptWorkingCopy(context.Background(), identity, "main", time.Second); !errors.Is(err, shimwire.ErrMalformedFrame) {
		t.Fatalf("AdoptWorkingCopy of the branch main = %v, want the frame refused before it is sent", err)
	}
}

// Under a pane user the shim that answers each request is the pane's own, which a pane runs, so
// a refusal's words are the pane's to write, as long as it likes up to the frames a chunked line
// carries: the refusal, which supervise logs and keeps as the claim's last failure, carries at
// most paneuser.LineKept bytes of them, its start and its end, and names the bytes cut. A shim's
// own answer to a read of its workspace comes cut to its two ends already, within that bound
// (shimwire.CutAnswerError), and its end is the note a failed jj command carries on a git lock
// (workspace.StaleGitLockNote), which says what to do about the lock: the refusal carries that
// answer as the shim cut it, the note's last sentence and the shim's count of the bytes it cut
// among it.
//
// Each row runs in a testing/synctest bubble over an in-memory connection (paneBubble), so no wait
// of the daemon's or of the test's runs out while the daemon reads the pane's megabyte.
func TestARefusalCarriesABoundedPartOfWhatTheShimWrote(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"

	t.Run("a refusal of an adoption the pane wrote whole", func(t *testing.T) {
		t.Parallel()
		paneBubble(t, func(t *testing.T, h *harness) {
			p := h.connect(testToken)
			conn := h.conn()
			wrote := mark + strings.Repeat("Q", 1<<20)

			result := async(func() error {
				return conn.AdoptWorkingCopy(context.Background(), runtime.GitIdentity{Name: "legion-bot", Email: "bot@legion.dev"}, "", 3*time.Second)
			})
			request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
			p.sendChunked("adopt-refused-1", mustJSON(t, shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: false, Error: wrote}))
			err := awaitResult(t, result)

			var refused *RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("AdoptWorkingCopy = %v, want a RefusedError carrying the shim's words", err)
			}
			paneusertest.CutToTheBound(t, refused.Reason, mark, "Q", len(wrote))
			paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(wrote))
		})
	})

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

// paneBubble runs test in a testing/synctest bubble on a listener the harness serves over
// in-memory connections (harnessOptions.pipe). A pane's shim may write a frame of a megabyte, and
// the daemon reads and cuts it for as long as the machine takes, which under -race on a loaded
// runner is longer than a wait of the daemon's or of the test's. In the bubble those waits run on
// its clock, which moves only once every goroutine in it is durably blocked, so one runs out only
// when the daemon waits on something in the bubble that never comes, never while it is reading. A
// daemon spinning, or stuck on a mutex, holds the clock still: that test ends at go test's
// -timeout, with every goroutine's stack, rather than at the wait.
func paneBubble(t *testing.T, test func(t *testing.T, h *harness)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		test(t, startListener(t, harnessOptions{pipe: true}))
	})
}

// A reason the pane's shim already cut (shimwire.CutAnswerError) is within the bound the daemon
// cuts a refusal to, the words that name the bytes the shim cut among it, so the refusal carries
// it as the shim answered it: the error, the log line and the claim's record name the bytes the
// shim cut, and no count of the daemon's own taken over the shim's words. The reason is 10,026
// bytes, as a failed jj command's can be, and reaches the daemon as each request's refusal.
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
		{"a refusal of an adoption", func(t *testing.T, p *peer, conn *Conn) error {
			result := async(func() error {
				return conn.AdoptWorkingCopy(context.Background(), runtime.GitIdentity{Name: "legion-bot", Email: "bot@legion.dev"}, "", 3*time.Second)
			})
			request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
			p.send(shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: false, Error: answered})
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

// middleOf is the 120 bytes or so about the middle of text, where a cut that keeps a text's two
// ends puts the words that name the bytes it cut.
func middleOf(text string) string {
	return text[max(0, len(text)/2-60):min(len(text), len(text)/2+60)]
}

// A prompt's result and an extension's failure carry the worker's Oh My Pi's own words, which the
// pane's shim forwards and a pane can write as long as a frame holds: the result the supervisor
// logs and keeps, and the line the daemon logs of the failure, carry at most paneuser.LineKept
// bytes of them and name the bytes cut.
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

// Under a pane user every frame is the pane's own shim's to write, as long as a chunked frame
// holds, and each text of one that the stream carries on reaches its reader cut to
// paneuser.LineKept: each a refusal's code and its request id, a prompt's result and its error's
// provider, model and code, a turn's delivery id, a tool step's name and call id, the model a
// message answered with, a response's command, and the models a launch's totals name. A text an
// event or an error carries names the bytes cut itself, since the supervisor, the store and the
// workflow read it on lines and rows of their own; a value only the stream's own line logs is cut
// on that line, whose cut_bytes names them (paneuser.CutAttrs). Each row runs in a testing/synctest
// bubble over an in-memory connection (paneBubble).
func TestEveryTextAPanesShimSendsReachesItsReaderCutToTheBound(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"
	wrote := mark + strings.Repeat("Q", 1<<20)
	for _, row := range []struct {
		name string
		// send has the pane's shim write wrote where the row says, and answers each text the
		// daemon carried on of it that names its own cut (texts) and each line the stream logged
		// with it cut on the line (lines).
		send func(t *testing.T, h *harness) (texts, lines []string)
	}{
		{"a late refusal's code, on the line that logs it", func(t *testing.T, h *harness) ([]string, []string) {
			p, frame := h.prompted()
			p.sendChunked("late-refusal", mustJSON(t, shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Error: "Agent is busy", Code: wrote}))
			nextAs[LateRefusal](t, h)
			return nil, []string{h.logged("worker-stream: prompt refused after its acknowledgement")}
		}},
		{"a refusal replayed from an earlier connection: the delivery its request id names", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			p.sendChunked("replayed-refusal", mustJSON(t, shimwire.Response{ID: wrote + promptIDSeparator + "x", Command: shimwire.TypePrompt, Error: "Agent is busy", Code: shimwire.CodeSessionBusy}))
			refusal := nextAs[LateRefusal](t, h)
			return []string{refusal.DeliveryID, h.logged("worker-stream: a refusal replayed from an earlier connection names its delivery")}, nil
		}},
		{"a refusal nobody waits on: its request id, on the line that logs it", func(t *testing.T, h *harness) ([]string, []string) {
			p := h.connect(testToken)
			p.sendChunked("unattributed-refusal", mustJSON(t, shimwire.Response{ID: wrote, Command: shimwire.TypePrompt, Error: "Agent is busy"}))
			// The stream reads frames in order, so the line is logged once the next frame's
			// event is out.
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

// Totals that name a model twice, or count one with no call, are no totals, and the error that
// refuses them quotes the model's name: a pane's shim chose it, so the error quotes a short part
// of it and no more, whether it answers the read of the totals or the line that drops a launch's
// final totals logs it. It runs in a testing/synctest bubble over an in-memory connection
// (paneBubble).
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
		// The stream reads frames in order, so the line is logged once the next frame's event is out.
		p.send(shimwire.AgentStart{})
		nextAs[TurnStart](t, h)

		for _, said := range []string{err.Error(), h.logged("worker-stream: dropped a model_totals_final frame that is not valid")} {
			if kept := strings.Count(said, "Q"); !strings.Contains(said, mark) || kept > paneuser.LineKept {
				t.Errorf("the refusal says %d bytes, %d of them of the %d the shim wrote, want a part of the model's name of at most %d", len(said), kept, len(wrote), paneuser.LineKept)
			}
		}
	})
}

// prompted is a peer connected to h whose prompt of delivery-1 the agent acknowledged, and the
// prompt's frame.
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

// nextAs is h's next event, failing t unless it is an E.
func nextAs[E Event](t *testing.T, h *harness) E {
	t.Helper()
	event := h.next()
	got, ok := event.(E)
	if !ok {
		t.Fatalf("the next event is a %T, want a %T", event, got)
	}
	return got
}

// logged is the last line h logged that begins with message, failing the test where it logged
// none. The stream logs a frame's line before it pushes the frame's event, so a row reads it once
// that event, or a later frame's, is out.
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

// cutOnTheLine fails t unless line, a line the stream logged with a value a pane's shim chose,
// mark followed by a run of fill, wrote bytes in all, holds at most paneuser.LineKept bytes of it
// and names the bytes cut on the line (paneuser.CutBytesKey).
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

// The adoption names the branch of the task whose working copy the shim adopts, on the wire:
// `"branch":"legion/INFRA-1.d"`. The issue's own working copy, "", is a frame with no branch key,
// the line a shim built before the key reads as it always has.
func TestAnAdoptionFrameCarriesItsBranch(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	identity := runtime.GitIdentity{Name: "legion-bot", Email: "bot@legion.dev"}
	for _, branch := range []string{"legion/INFRA-1.d", ""} {
		result := async(func() error { return conn.AdoptWorkingCopy(context.Background(), identity, branch, 3*time.Second) })
		request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
		p.send(shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: true})
		if err := awaitResult(t, result); err != nil {
			t.Fatalf("AdoptWorkingCopy(%q): %v", branch, err)
		}
		var line string
		for _, written := range p.lines() {
			if strings.Contains(written, `"id":"`+request.ID+`"`) {
				line = written
			}
		}
		switch {
		case line == "":
			t.Fatalf("no line of the wire carries the adoption %s", request.ID)
		case branch != "" && !strings.Contains(line, `"branch":"`+branch+`"`):
			t.Errorf("the adoption of %s went on the wire as %s, which names no branch %s", branch, line, branch)
		case branch == "" && strings.Contains(line, `"branch"`):
			t.Errorf("the adoption of the issue's own working copy went on the wire as %s, want no branch key", line)
		}
	}
}

// The start at the branch is a request the shim answers itself: the frame names the bookmark, the
// base and the shim's budget, and the answer is what the shim did. A refusal is
// runtime.ErrStartAtRefused carrying the shim's words and minted runtime.OutcomeStartAtRefused,
// and so is an older shim's, which forwards the frame to Oh My Pi and gets its unknown-command
// answer. An answer whose commit is no commit id is no answer to act on, and is not read as a
// refusal either.
func TestStartAtBranchAsksTheShimAndReadsItsAnswer(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	at := runtime.StartAt{Bookmark: "legion/ACME-1", Base: "main", MergedHead: strings.Repeat("e", 40)}
	from, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	var started runtime.StartedAt
	start := func() <-chan error {
		return async(func() error {
			var err error
			started, err = conn.StartAtBranch(context.Background(), at, 3*time.Second)
			return err
		})
	}

	result := start()
	request := p.expect(shimwire.TypeStartAtBranch).(shimwire.StartAtBranch)
	if request.Bookmark != at.Bookmark || request.Base != at.Base || request.MergedHead != at.MergedHead || request.TimeoutMs != 3000 || request.ID == "" {
		t.Fatalf("start-at-branch frame = %#v", request)
	}
	p.send(shimwire.StartAtBranchResult{ID: request.ID, OK: true, Moved: true, From: from, At: head, BehindBase: true})
	if err := awaitResult(t, result); err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: from, At: head, BehindBase: true}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}

	for _, answer := range []func(id string) shimwire.Frame{
		func(id string) shimwire.Frame {
			return shimwire.StartAtBranchResult{ID: id, Error: "Bookmark legion/ACME-1 is conflicted."}
		},
		func(id string) shimwire.Frame {
			return shimwire.Response{ID: id, Command: shimwire.TypeStartAtBranch, Success: false, Error: "Unknown command: start-at-branch"}
		},
	} {
		result := start()
		request := p.expect(shimwire.TypeStartAtBranch).(shimwire.StartAtBranch)
		refusal := answer(request.ID)
		p.send(refusal)
		err := awaitResult(t, result)
		if !errors.Is(err, runtime.ErrStartAtRefused) || runtime.RefusalReason(err) == "" || runtime.RefusalOutcome(err) != runtime.OutcomeStartAtRefused {
			t.Fatalf("StartAtBranch answered %#v = %v (outcome %q), want runtime.ErrStartAtRefused carrying the far side's words, minted %q",
				refusal, err, runtime.RefusalOutcome(err), runtime.OutcomeStartAtRefused)
		}
	}

	result = start()
	request = p.expect(shimwire.TypeStartAtBranch).(shimwire.StartAtBranch)
	p.send(shimwire.StartAtBranchResult{ID: request.ID, OK: true, From: "main", At: head})
	if err := awaitResult(t, result); err == nil || errors.Is(err, runtime.ErrStartAtRefused) {
		t.Fatalf("StartAtBranch answered with no commit id = %v, want an error that is no refusal", err)
	}
}

// The adoption and the start at the branch are each awaited for the budget the shim is told and the
// RPC timeout more, the round trip: under a pane user the shim that answers them is a process of
// that user's, which can read the frame and never answer. Each request returns runtime.ErrNoAnswer,
// and not before that sum has passed: a failure that is no refusal of either and no close. The
// connection stays open: the shim's late answer reaches no request, and the next request goes out
// on the same connection and takes its own answer. The budget and the RPC timeout each fall short
// of the sum, so a wait for either alone fails the row.
func TestAnUnansweredAdoptionOrStartEndsAtItsBudgetAndTheRPCTimeout(t *testing.T) {
	const timeout, rpcTimeout = 200 * time.Millisecond, 150 * time.Millisecond
	identity := runtime.GitIdentity{Name: "legion-bot", Email: "bot@legion.dev"}
	at := runtime.StartAt{Bookmark: "legion/ACME-1", Base: "main", MergedHead: strings.Repeat("e", 40)}
	for _, row := range []struct {
		name string
		// ask sends the request over conn and returns its error.
		ask func(conn *Conn) error
		// read is the shim's read of the request's frame: the frame's id and the budget it names.
		read func(p *peer) (id string, timeoutMs int)
		// answer is the shim's successful answer to the request of id.
		answer func(id string) shimwire.Frame
		// refused is the refusal of this request, which a request that got no answer is not.
		refused error
	}{
		{name: "the adoption of a task's working copy",
			ask: func(conn *Conn) error {
				return conn.AdoptWorkingCopy(context.Background(), identity, "legion/ACME-1.d", timeout)
			},
			read: func(p *peer) (string, int) {
				request := p.expect(shimwire.TypeAdoptWorkingCopy).(shimwire.AdoptWorkingCopy)
				return request.ID, request.TimeoutMs
			},
			answer:  func(id string) shimwire.Frame { return shimwire.AdoptWorkingCopyResult{ID: id, OK: true} },
			refused: runtime.ErrAdoptRefused,
		},
		{name: "the start at the branch",
			ask: func(conn *Conn) error {
				_, err := conn.StartAtBranch(context.Background(), at, timeout)
				return err
			},
			read: func(p *peer) (string, int) {
				request := p.expect(shimwire.TypeStartAtBranch).(shimwire.StartAtBranch)
				return request.ID, request.TimeoutMs
			},
			answer: func(id string) shimwire.Frame {
				return shimwire.StartAtBranchResult{ID: id, OK: true, Moved: true, From: strings.Repeat("a", 40), At: strings.Repeat("b", 40)}
			},
			refused: runtime.ErrStartAtRefused,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: rpcTimeout})
			p := h.connect(testToken)
			conn := h.conn()

			began := time.Now()
			result := async(func() error { return row.ask(conn) })
			id, budget := row.read(p)
			if budget != int(timeout.Milliseconds()) {
				t.Fatalf("the shim was told a budget of %d ms, want %d", budget, timeout.Milliseconds())
			}
			err := awaitResult(t, result)
			waited := time.Since(began)
			if !errors.Is(err, runtime.ErrNoAnswer) || errors.Is(err, row.refused) || isClosed(err) {
				t.Fatalf("%s that the shim never answered = %v, want runtime.ErrNoAnswer, and neither a refusal nor a close", row.name, err)
			}
			if waited < timeout+rpcTimeout {
				t.Fatalf("%s that the shim never answered returned after %s, before its budget and the RPC timeout, %s, had passed", row.name, waited, timeout+rpcTimeout)
			}

			p.send(row.answer(id))
			result = async(func() error { return row.ask(conn) })
			next, _ := row.read(p)
			p.send(row.answer(next))
			if err := awaitResult(t, result); err != nil {
				t.Fatalf("%s after the unanswered one = %v, want the shim's answer on the same connection", row.name, err)
			}
			if h.conn() != conn {
				t.Fatal("the claim's connection after the unanswered request is not the same open connection")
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
	if !errors.As(err, &refused) || refused.Command != shimwire.TypeAgentSecretsEnrollment || refused.Reason != "key dir is read-only" {
		t.Fatalf("err = %v, want a RefusedError with the shim's reason", err)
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

// A shim that cannot read its token refuses the request, and a shim built before the request
// forwards it to OMP, which refuses it as an unknown command: both are runtime.ErrTokenRefused,
// which no retry with the same shim changes.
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
			if errors.Is(err, runtime.ErrPromptRefused) {
				t.Fatal("a refused token request reads as a refused prompt")
			}
		})
	}
}

// readWorkspace runs WorkspaceWork of INFRA-945 within timeout, with no merged head, on its own
// goroutine, since the read waits for the peer. The work it read is set once its error has arrived.
func readWorkspace(ctx context.Context, conn *Conn, timeout time.Duration) (<-chan error, *runtime.WorkspaceWork) {
	var got runtime.WorkspaceWork
	return async(func() (err error) {
		got, err = conn.WorkspaceWork(ctx, "INFRA-945", timeout, nil)
		return err
	}), &got
}

// olderShimRefusal is Oh My Pi's answer to the workspace read of request id that a shim built
// before the read sent on to it: a response frame, `success: false`, with Oh My Pi's words for a
// command it does not know.
func olderShimRefusal(id string) shimwire.Response {
	return shimwire.Response{ID: id, Command: shimwire.TypeWorkspaceWork, Success: false, Error: "Unknown command: workspace-work"}
}

// writesNothingMore proves that conn wrote no frame since the peer's last expect. One connection
// writes its frames in order, so the next frame the peer reads must be the token request sent
// now, a frame of another type.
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

// workspaceReads is how many workspace-work frames the peer has read so far.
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

// answerRead has the peer read the next workspace read and answer it with a reading of one commit,
// and returns that reading as the read must return it.
func answerRead(t *testing.T, p *peer) runtime.WorkspaceWork {
	t.Helper()
	head, commit := strings.Repeat("c", 40), strings.Repeat("d", 40)
	request := p.expect(shimwire.TypeWorkspaceWork).(shimwire.WorkspaceWork)
	p.send(shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head, Changed: true, Commits: []string{commit}, Count: 1})
	return runtime.WorkspaceWork{Head: head, Changed: true, Commits: []string{commit}, Count: 1}
}

// A shim built before the workspace read sends the frame on to Oh My Pi, which refuses it in a
// `response` frame. That frame says the shim cannot read: the error is
// runtime.ErrShimCannotReadWorkspace, and also a *RefusedError that carries Oh My Pi's words. It is
// never a workspace with no work, and never a refused prompt, which the supervisor would charge to
// the claim's prompt budget. The connection keeps the answer: a second read returns the same error
// at once and writes no frame, so the shim is asked once on this connection.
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

// waitedOn is the context of a workspace read that says when the read first waits on it (await).
// The read first calls Done once it has passed its check of the refusal its connection kept: in the
// wait for the read in flight (takeWorkspaceRead), or as its request derives its bound from the
// context before it writes its frame (request). So once a read waited on its context, it has
// chosen to wait or to send, and an answer sent after that cannot change the choice.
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

// await returns once the read waited on c, and fails the test when it does not within the wait.
func (c *waitedOn) await(t *testing.T) {
	t.Helper()
	select {
	case <-c.waiting:
	case <-time.After(wait):
		t.Fatal("the read did not wait on its context within the wait")
	}
}

// Two reads in flight together on one connection send one workspace-work frame while no answer
// has said which shim it is: the second read waits for the answer to the first. Where that answer
// is an older shim's refusal in a `response` frame, the second read returns the refusal the
// connection kept and writes nothing, so the shim is asked once. Where it is the shim's own result
// frame, the second read then sends a frame of its own and reads its answer. The second read has
// waited on its context before the first one is answered (waitedOn), so a second read that sends
// its own frame at once fails here: the peer reads that frame where the next one must be the token
// request (writesNothingMore), or the frame is never answered and the read does not return.
func TestTwoReadsInFlightTogetherSendOneFrameUntilTheShimAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(id string) shimwire.Frame
		// cannotRead is whether the answer is an older shim's refusal, which the second read
		// returns with no frame of its own.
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

// A read that waits for the read in flight on its connection ends with its own context: its
// caller's cancel is its error at once, never runtime.ErrShimCannotReadWorkspace, and it writes no
// frame. The read in flight still gets its answer.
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

// A shim that knows the read answers in a workspace-work-result frame. Its refusal there (its jj
// read failed) and an answer the wire refuses are each a read that could not be made, never
// runtime.ErrShimCannotReadWorkspace, and the next read on the same connection sends the frame
// again. The second answer is read.
func TestARefusalInsideAWorkspaceWorkResultIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer shimwire.WorkspaceWorkResult
		// failed is whether the read's error is the one this row needs.
		failed func(err error) bool
	}{
		{"the shim's refusal", shimwire.WorkspaceWorkResult{OK: false, Error: "jj: the working copy is stale"}, func(err error) bool {
			var refused *RefusedError
			return errors.As(err, &refused) && refused.Reason == "jj: the working copy is stale"
		}},
		{"a malformed answer", shimwire.WorkspaceWorkResult{OK: true, Head: "not-a-commit"}, func(err error) bool {
			return errors.Is(err, shimwire.ErrMalformedFrame)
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

// A shim built between the shim's read and the launcher's answers the read and says nothing of it
// in its hello. The daemon still sends it the read, and returns its answer.
func TestAShimThatStatesNoCapabilityIsStillRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connectWith(shimwire.Hello2{BootToken: testToken})
	result, got := readWorkspace(context.Background(), h.conn(), time.Minute)
	want := answerRead(t, p)
	if err := awaitResult(t, result); err != nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("the read = %+v, %v; want the shim's answer %+v", *got, err, want)
	}
}

// A read whose answer does not come in time, by the read's own bound or by the caller's cancel, is
// a read that could not be made, never runtime.ErrShimCannotReadWorkspace, and the next read on the
// same connection sends the frame again.
func TestATimeoutOfTheReadIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rpcTimeout time.Duration
		// read starts the first read on conn and returns its result and what ends it unanswered.
		read func(conn *Conn) (result <-chan error, end func())
		// failed is whether the read's error is the one this row needs.
		failed func(err error) bool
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

// The connection keeps an older shim's answer, not the claim: a shim of the claim that connects
// again is a new connection, which is asked the read once, and its answer is read.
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
	if event := h.next(); event != (Closed{Claim: testClaim}) {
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

// The frame an answer comes in decides whether the shim cannot read, never the words in it. Oh My
// Pi's response frame is runtime.ErrShimCannotReadWorkspace whatever its words, and the connection
// asks no more. The shim's own result frame is a read that could not be made even with Oh My Pi's
// words in it, and the connection asks again.
func TestTheFrameDecidesNotTheText(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answer     func(id string) shimwire.Frame
		cannotRead bool
	}{
		{"a response frame with Oh My Pi's words", func(id string) shimwire.Frame { return olderShimRefusal(id) }, true},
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

// The workspace read carries the merged heads the daemon gives it in its frame
// (shimwire.WorkspaceWork.MergedHeads), in their order, so the shim leaves each and its ancestors
// out of the work it counts. More heads than the frame's bound is the read's error, the frame's
// own refusal, and nothing reaches the shim: the next read the shim receives is the one after it.
// Dropping the heads from the frame, or sending a frame over the bound, fails this test.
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

// connectCounting is a peer whose hello says that its shim counts its launch's calls by model:
// hello sent, hello_ack read, and the Hello event consumed.
func (h *harness) connectCounting() *peer {
	h.t.Helper()
	return h.connectWith(shimwire.Hello2{BootToken: testToken, ModelTotals: true})
}

// someTotals is what a shim counted by its fourth read: two models, and one call whose model name
// is outside the form.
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

// readModelTotals runs ModelTotals on its own goroutine, since the read waits for the peer. The
// totals it read are set once its error has arrived.
func readModelTotals(ctx context.Context, conn *Conn) (<-chan error, *runtime.LaunchTotals) {
	var got runtime.LaunchTotals
	return async(func() (err error) {
		got, err = conn.ModelTotals(ctx)
		return err
	}), &got
}

// The shim counts its launch's calls by model. The daemon reads them with a round trip that the
// shim answers itself, so no negotiation goes first. The answer names the launch by the generation
// that its hello was registered for. An answer that is not valid is an error, never totals.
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
	if want := (runtime.LaunchTotals{Generation: testGeneration, Totals: someTotals()}); !reflect.DeepEqual(*got, want) {
		t.Fatalf("ModelTotals = %#v, want %#v", *got, want)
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

// A shim whose hello did not say that it counts its calls cannot answer a read of them. An older
// shim forwards the frame to its harness, and a stand-in shim ignores it. So the read fails at once
// and writes nothing, and no fact waits for an answer that cannot come.
func TestAReadOfAShimThatSaidNothingFailsAtOnce(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	conn := h.conn()
	result, _ := readModelTotals(context.Background(), conn)
	err := awaitReturn(t, result, "the read waited for an answer from a shim that never offered one")
	if !errors.Is(err, ErrNoModelTotals) {
		t.Fatalf("ModelTotals of a shim that said nothing = %v, want ErrNoModelTotals", err)
	}
	// The peer reads frames in the order they were written, so the shutdown written next is the
	// first frame it reads.
	if err := conn.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	p.expect(shimwire.TypeShutdown)
}

// The shim sends its launch's last totals unasked once its harness exits. A valid frame is an event
// of the launch that the hello was registered for. A frame that is not valid is dropped, with one
// line naming the claim.
func TestAFinalTotalsFrameIsAnEventOfItsLaunch(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connectCounting()
	unnumbered := someTotals()
	unnumbered.Read = 0
	p.send(shimwire.ModelTotalsFinal{Totals: unnumbered})
	p.send(shimwire.ModelTotalsFinal{Totals: someTotals()})
	p.conn.Close()
	for _, want := range []Event{
		FinalTotals{Claim: testClaim, Generation: testGeneration, Totals: someTotals()},
		Closed{Claim: testClaim},
	} {
		if got := h.next(); !reflect.DeepEqual(got, want) {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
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

// A peer that forwards the frame to its harness gets the harness's refusal of a command that it
// does not know. A shim that cannot give its totals answers with its reason. Each is a refusal
// that carries its words, and never a refused prompt.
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
			if errors.Is(err, runtime.ErrPromptRefused) {
				t.Fatal("a refused read of the totals reads as a refused prompt")
			}
		})
	}
}

// pipeConn is a connection over one end of a net.Pipe, with the RPC timeout given, whose shim said
// that it counts its calls. A pipe holds no byte: each write waits until the other end reads it. So
// a test knows where a send waits, whatever the host's socket buffers.
func pipeConn(t *testing.T, rpcTimeout time.Duration) (*Conn, net.Conn) {
	t.Helper()
	daemonEnd, shimEnd := net.Pipe()
	events := newEventQueue()
	t.Cleanup(func() {
		daemonEnd.Close()
		shimEnd.Close()
		events.close()
	})
	conn := newConn(daemonEnd, testClaim, rpcTimeout, slog.New(&logRecorder{}), events)
	conn.modelTotals = true
	return conn, shimEnd
}

// doneWatch is a context that says when its Done is first asked for. A read with no bound of its
// own first asks for it as it starts to wait for the connection's writer.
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

// A read of the totals is bounded by its caller's context, and that bound covers its whole send.
// The RPC timeout also caps its write. A read whose frame waits behind another frame, or whose own
// write the shim does not drain, ends with its context. It does not wait for the RPC timeout of
// the write.
func TestAModelTotalsReadEndsWithItsContextWhileItsSendIsBlocked(t *testing.T) {
	t.Run("another frame holds the writer", func(t *testing.T) {
		conn, shimEnd := pipeConn(t, time.Hour)
		prompt := shimwire.Prompt{ID: "delivery-1.a", DeliveryID: "delivery-1", Message: "verify #41"}
		written := async(func() error { return conn.write(prompt) })
		// One byte read: the prompt's write has begun, holds the writer and waits for the rest.
		first := make([]byte, 1)
		if err := awaitReturn(t, async(func() error { _, err := io.ReadFull(shimEnd, first); return err }),
			"the prompt's write did not begin"); err != nil {
			t.Fatalf("read the prompt's first byte: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		waiting := newDoneWatch(ctx)
		result, _ := readModelTotals(waiting, conn)
		// The context is ended only once the read waits on it for the writer. So no check made
		// before the wait can end the read in its place.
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

		// The rest of the prompt's line, and then nothing: the read wrote no frame.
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
		// One byte read: the read's own write has begun and waits for the rest.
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
		// The cut write closed the connection, since the shim holds part of a frame. So the shim's
		// end reads to the end of the stream, and what it read is no whole line.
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

// A frame written outside a request, such as the shutdown, has no context to end its write. A shim
// that reads nothing still cannot hold it: the RPC timeout ends the write, and the connection
// closes.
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

// A request with a long bound, such as a compaction, still writes within the RPC timeout. A shim
// that stops reading mid-frame cannot hold the writer for the whole bound. The write ends, the
// connection closes, and a shutdown waiting behind it returns.
func TestALongRequestsBlockedWriteEndsAtTheRPCTimeout(t *testing.T) {
	conn, shimEnd := pipeConn(t, 50*time.Millisecond)
	conn.negotiated = true
	compact := async(func() error {
		return conn.Compact(context.Background(), "Write the summary as text.", time.Hour)
	})
	// One byte read: the compaction's write has begun, holds the writer and waits for the rest.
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

// A request's bound also covers its wait for the writer. A prompt whose context ends while another
// frame holds the writer writes no frame. So it is not runtime.ErrPromptUnanswered, which says the
// prompt went out and may still run. The shim reads nothing of it.
func TestAPromptWhoseBoundEndsBeforeItsWriteIsNotUnanswered(t *testing.T) {
	conn, shimEnd := pipeConn(t, 2*time.Second)
	conn.negotiated = true
	// The compaction's own end is not this test's: the cleanup closes the pipe under it.
	async(func() error {
		return conn.Compact(context.Background(), "Write the summary as text.", time.Hour)
	})
	// One byte read: the compaction's write has begun and holds the writer.
	first := make([]byte, 1)
	if err := awaitReturn(t, async(func() error { _, err := io.ReadFull(shimEnd, first); return err }),
		"the compaction's write did not begin"); err != nil {
		t.Fatalf("read the compaction's first byte: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := awaitReturn(t, async(func() error { _, err := conn.Prompt(ctx, "delivery-1", "verify #41"); return err }),
		"the prompt did not return once its context ended")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runtime.ErrPromptUnanswered) {
		t.Fatalf("Prompt whose context ended while it waited for the writer = %v, want the deadline and not runtime.ErrPromptUnanswered: no prompt was written", err)
	}
	// Read what the stream holds now, the rest of the compaction's frame, until the pipe stays
	// quiet. A prompt written after the compaction would be read here too.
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

// The wait for the totals' answer is bounded by its caller's context, not by the RPC timeout. A
// request bounded by the RPC timeout, started after the read went out, runs out first. The read
// still takes the shim's answer that comes after.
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
	totals := someTotals()
	p.send(shimwire.ModelTotalsResult{ID: request.ID, OK: true, Totals: &totals})
	if err := awaitReturn(t, result, "the read did not return once the shim answered"); err != nil {
		t.Fatalf("ModelTotals answered after the RPC timeout ran out = %v, want the shim's totals", err)
	}
	if want := (runtime.LaunchTotals{Generation: testGeneration, Totals: totals}); !reflect.DeepEqual(*got, want) {
		t.Fatalf("ModelTotals = %#v, want %#v", *got, want)
	}
}

package stream

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.Conn = (*Conn)(nil)

var (
	ErrClosed        = errors.New("worker stream closed")
	ErrNoModelTotals = errors.New("the shim's hello did not offer its launch's model totals")
)

// A refusal of a token request is runtime.ErrTokenRefused. A workspace-read refusal from
// Oh My Pi is wrapped as runtime.ErrShimCannotReadWorkspace only at WorkspaceWork, since the
// shim's own refusal of a read uses the same command.
type RefusedError struct {
	Claim   claim.Token
	Command string
	Reason  string
}

// A pane can supply unbounded refusal text; cut it before it reaches a log or a claim record.
func (c *Conn) refusal(command, reason string) *RefusedError {
	return &RefusedError{Claim: c.claim, Command: command, Reason: paneuser.CutText(reason)}
}

func (e *RefusedError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("worker-stream: %s refused %s", e.Claim, e.Command)
	}
	return fmt.Sprintf("worker-stream: %s refused %s: %s", e.Claim, e.Command, e.Reason)
}

func (e *RefusedError) RefusalReason() string { return e.Reason }

func (e *RefusedError) Is(target error) bool {
	switch target {
	case runtime.ErrTokenRefused:
		return e.Command == shimwire.TypeAgentSecretsToken
	}
	return false
}

const protocolVersion = 2

type Conn struct {
	seq         uint64
	generation  uint64
	modelTotals bool
	claim       claim.Token
	nc          net.Conn
	writer      *shimwire.Writer
	rpcTimeout  time.Duration
	log         *slog.Logger
	events      *eventQueue

	mu                sync.Mutex
	pending           map[string]chan shimwire.Frame
	closed            bool
	done              chan struct{}
	workspaceUnread   error
	workspaceAsking   chan struct{}
	workspaceAnswered bool

	negotiation chan struct{}
	negotiated  bool
}

func newConn(nc net.Conn, token claim.Token, rpcTimeout time.Duration, log *slog.Logger, events *eventQueue) *Conn {
	return &Conn{
		claim:           token,
		nc:              nc,
		writer:          shimwire.NewWriter(connWriter{nc: nc, timeout: rpcTimeout}),
		rpcTimeout:      rpcTimeout,
		log:             log,
		events:          events,
		pending:         map[string]chan shimwire.Frame{},
		done:            make(chan struct{}),
		workspaceAsking: make(chan struct{}, 1),
		negotiation:     make(chan struct{}, 1),
	}
}

func (c *Conn) Negotiate(ctx context.Context) error {
	select {
	case c.negotiation <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("worker-stream: %s %s: %w", c.claim, shimwire.TypeNegotiateProtocol, ctx.Err())
	}
	defer func() { <-c.negotiation }()
	if c.negotiated {
		return nil
	}
	id := rand.Text()
	if _, err := c.call(ctx, shimwire.NegotiateProtocol{ID: id, ProtocolVersion: protocolVersion}, id); err != nil {
		return err
	}
	c.negotiated = true
	return nil
}

func (c *Conn) Sequence() uint64 { return c.seq }

// GetState reads the agent's turn and startup state. An answer that does not say whether a turn
// is running is an error, never "not streaming": the supervisor uses an idle answer to end a
// turn whose end it did not read (supervise's askTurnOver).
func (c *Conn) GetState(ctx context.Context) (runtime.ConnState, error) {
	if err := c.Negotiate(ctx); err != nil {
		return runtime.ConnState{}, err
	}
	id := rand.Text()
	response, err := c.call(ctx, shimwire.GetState{ID: id}, id)
	if err != nil {
		return runtime.ConnState{}, err
	}
	var data shimwire.StateData
	if len(response.Data) > 0 {
		if err := json.Unmarshal(response.Data, &data); err != nil {
			return runtime.ConnState{}, fmt.Errorf("worker-stream: %s get_state answer: %w", c.claim, err)
		}
	}
	if data.IsStreaming == nil {
		return runtime.ConnState{}, fmt.Errorf("worker-stream: %s get_state answer carries no data.isStreaming", c.claim)
	}
	return runtime.ConnState{IsStreaming: *data.IsStreaming, StartupHold: data.StartupHold}, nil
}

func (c *Conn) Compact(ctx context.Context, customInstructions string, bound time.Duration) error {
	if err := c.Negotiate(ctx); err != nil {
		return err
	}
	id := rand.Text()
	frame := shimwire.Handoff{ID: id, CustomInstructions: customInstructions}
	if err := frame.Validate(); err != nil {
		return fmt.Errorf("worker-stream: %s: %w", c.claim, err)
	}
	response, err := c.callWithin(ctx, frame, id, bound)
	if err != nil {
		return err
	}
	return c.handoffResult(response.Data)
}

func (c *Conn) handoffResult(data json.RawMessage) error {
	var result *struct{}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &result); err != nil {
			c.log.Warn("worker-stream: the handoff's result is not an object; the session is not reported shortened",
				"claim", c.claim, "error", err)
			return &RefusedError{Claim: c.claim, Command: shimwire.TypeHandoff, Reason: unreadHandoffReason}
		}
	}
	if result == nil {
		return &RefusedError{Claim: c.claim, Command: shimwire.TypeHandoff, Reason: noHandoffReason}
	}
	return nil
}

const (
	noHandoffReason     = "Oh My Pi made no handoff document. The session did not change."
	unreadHandoffReason = "Oh My Pi gave a handoff result that is not an object. The daemon cannot say if the session changed."
)

func (c *Conn) Shutdown(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return fmt.Errorf("worker-stream: %s %s: %w", c.claim, shimwire.TypeShutdown, ErrClosed)
	}
	return c.write(shimwire.Shutdown{})
}

func (c *Conn) WorkspaceWork(ctx context.Context, issue string, timeout time.Duration, mergedHeads []string) (runtime.WorkspaceWork, error) {
	release, err := c.takeWorkspaceRead(ctx)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	defer release()
	id := rand.Text()
	frame := shimwire.WorkspaceWork{ID: id, Issue: issue, TimeoutMs: int(timeout.Milliseconds()), MergedHeads: mergedHeads}
	if err := frame.Validate(); err != nil {
		return runtime.WorkspaceWork{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
	}
	answer, err := c.request(ctx, frame, id, timeout+c.rpcTimeout)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	switch answer := answer.(type) {
	case shimwire.WorkspaceWorkResult:
		c.mu.Lock()
		c.workspaceAnswered = true
		c.mu.Unlock()
		work, refused, err := runtime.WorkspaceWorkOf(answer)
		switch {
		case err != nil:
			return runtime.WorkspaceWork{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
		case refused != "":
			return runtime.WorkspaceWork{}, c.refusal(shimwire.TypeWorkspaceWork, refused)
		}
		return work, nil
	case shimwire.Response:
		if !answer.Success {
			refused := c.refusal(shimwire.TypeWorkspaceWork, answer.Error)
			c.mu.Lock()
			if c.workspaceUnread == nil {
				c.workspaceUnread = fmt.Errorf("%w: %w", refused, runtime.ErrShimCannotReadWorkspace)
			}
			unread := c.workspaceUnread
			c.mu.Unlock()
			return runtime.WorkspaceWork{}, unread
		}
	}
	return runtime.WorkspaceWork{}, fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeWorkspaceWork, answer.FrameType())
}

func (c *Conn) takeWorkspaceRead(ctx context.Context) (release func(), err error) {
	c.mu.Lock()
	unread, answered := c.workspaceUnread, c.workspaceAnswered
	c.mu.Unlock()
	switch {
	case unread != nil:
		return nil, unread
	case answered:
		return func() {}, nil
	}
	select {
	case c.workspaceAsking <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("worker-stream: %s %s waited for the read in flight: %w", c.claim, shimwire.TypeWorkspaceWork, context.Cause(ctx))
	}
	c.mu.Lock()
	unread = c.workspaceUnread
	c.mu.Unlock()
	if unread != nil {
		<-c.workspaceAsking
		return nil, unread
	}
	return func() { <-c.workspaceAsking }, nil
}

func (c *Conn) AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error {
	id := rand.Text()
	frame := shimwire.AgentSecretsEnrollment{ID: id, EnrollmentID: enrollmentID}
	if err := frame.Validate(); err != nil {
		return fmt.Errorf("worker-stream: %s: %w", c.claim, err)
	}
	answer, err := c.request(ctx, frame, id, c.rpcTimeout)
	if err != nil {
		return err
	}
	switch answer := answer.(type) {
	case shimwire.AgentSecretsEnrollmentResult:
		if answer.OK {
			return nil
		}
		return c.refusal(shimwire.TypeAgentSecretsEnrollment, answer.Error)
	case shimwire.Response:
		if !answer.Success {
			return c.refusal(shimwire.TypeAgentSecretsEnrollment, answer.Error)
		}
	}
	return fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeAgentSecretsEnrollment, answer.FrameType())
}

func (c *Conn) AgentSecretsToken(ctx context.Context) (string, error) {
	id := rand.Text()
	answer, err := c.request(ctx, shimwire.AgentSecretsToken{ID: id}, id, c.rpcTimeout)
	if err != nil {
		return "", err
	}
	switch answer := answer.(type) {
	case shimwire.AgentSecretsTokenResult:
		if answer.OK {
			return answer.PodToken, nil
		}
		return "", c.refusal(shimwire.TypeAgentSecretsToken, answer.Error)
	case shimwire.Response:
		if !answer.Success {
			return "", c.refusal(shimwire.TypeAgentSecretsToken, answer.Error)
		}
	}
	return "", fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeAgentSecretsToken, answer.FrameType())
}

func (c *Conn) ModelTotals(ctx context.Context) (runtime.LaunchTotals, error) {
	if !c.modelTotals {
		return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s %s: %w", c.claim, shimwire.TypeModelTotals, ErrNoModelTotals)
	}
	id := rand.Text()
	answer, err := c.request(ctx, shimwire.ModelTotals{ID: id}, id, 0)
	if err != nil {
		return runtime.LaunchTotals{}, err
	}
	switch answer := answer.(type) {
	case shimwire.ModelTotalsResult:
		if err := answer.Validate(); err != nil {
			return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
		}
		if !answer.OK {
			return runtime.LaunchTotals{}, c.refusal(shimwire.TypeModelTotals, answer.Error)
		}
		return runtime.LaunchTotals{Generation: c.generation, Totals: cutTotals(*answer.Totals)}, nil
	case shimwire.Response:
		if !answer.Success {
			return runtime.LaunchTotals{}, c.refusal(shimwire.TypeModelTotals, answer.Error)
		}
	}
	return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeModelTotals, answer.FrameType())
}

func cutTotals(totals shimwire.Totals) shimwire.Totals {
	totals.SetModel = paneuser.CutText(totals.SetModel)
	for i := range totals.Counts {
		totals.Counts[i].Model = paneuser.CutText(totals.Counts[i].Model)
	}
	return totals
}

func (c *Conn) call(ctx context.Context, frame shimwire.Frame, id string) (shimwire.Response, error) {
	return c.callWithin(ctx, frame, id, c.rpcTimeout)
}

func (c *Conn) callWithin(ctx context.Context, frame shimwire.Frame, id string, bound time.Duration) (shimwire.Response, error) {
	answer, err := c.request(ctx, frame, id, bound)
	if err != nil {
		return shimwire.Response{}, err
	}
	command := frame.FrameType()
	response, ok := answer.(shimwire.Response)
	if !ok {
		return shimwire.Response{}, fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, command, answer.FrameType())
	}
	if response.Command != command {
		return shimwire.Response{}, fmt.Errorf("worker-stream: %s %s answered by a %s response", c.claim, command, paneuser.CutText(response.Command))
	}
	if !response.Success {
		return shimwire.Response{}, c.refusal(command, response.Error)
	}
	return response, nil
}

func (c *Conn) request(ctx context.Context, frame shimwire.Frame, id string, bound time.Duration) (shimwire.Frame, error) {
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, bound, runtime.ErrNoAnswer)
		defer cancel()
	}
	answer := make(chan shimwire.Frame, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("worker-stream: %s %s: %w", c.claim, frame.FrameType(), ErrClosed)
	}
	c.pending[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.writeWithin(ctx, frame); err != nil {
		return nil, err
	}
	select {
	case got := <-answer:
		return got, nil
	case <-c.done:
		// The reader hands an answer over before it ends, so one that raced the close is
		// still the answer.
		select {
		case got := <-answer:
			return got, nil
		default:
		}
		return nil, fmt.Errorf("worker-stream: %s %s: %w before it was answered", c.claim, frame.FrameType(), ErrClosed)
	case <-ctx.Done():
		// An answer the reader took at the moment the wait ran out is on its way and is the
		// answer.
		c.mu.Lock()
		_, still := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if !still {
			return <-answer, nil
		}
		return nil, fmt.Errorf("worker-stream: %s %s: %w", c.claim, frame.FrameType(), context.Cause(ctx))
	}
}

func (c *Conn) write(frame shimwire.Frame) error {
	return c.writeWithin(context.Background(), frame)
}

func (c *Conn) writeWithin(ctx context.Context, frame shimwire.Frame) error {
	if err := c.writer.WriteFrameContext(ctx, frame); err != nil {
		return fmt.Errorf("worker-stream: %s %s: %w", c.claim, frame.FrameType(), err)
	}
	return nil
}

func (c *Conn) read(src io.Reader) {
	reader := shimwire.NewReader(src)
	var chunks shimwire.Reassembler
	for {
		line, err := reader.ReadLine()
		if err != nil {
			if errors.Is(err, shimwire.ErrLineTooLong) {
				c.log.Warn("worker-stream: closing a stream that sent a line over the frame limit", "claim", c.claim, "error", err)
			}
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			c.logNotAFrame(line, err)
			continue
		}
		if chunk, ok := frame.(shimwire.RPCChunk); ok {
			whole, err := chunks.Push(chunk)
			if err != nil {
				c.log.Warn("worker-stream: dropped an rpc_chunk sequence", "claim", c.claim, "error", err)
				continue
			}
			if whole == nil {
				continue
			}
			if frame, err = shimwire.Decode(whole); err != nil {
				c.logNotAFrame(whole, err)
				continue
			}
		} else if err := chunks.Interrupt(); err != nil {
			c.log.Warn("worker-stream: dropped an rpc_chunk sequence", "claim", c.claim, "error", err)
		}
		c.dispatch(frame)
	}
}

func (c *Conn) logNotAFrame(line []byte, err error) {
	if errors.Is(err, shimwire.ErrNotAFrame) {
		c.log.Warn("worker-stream: ignoring a line that is not a JSON object", "claim", c.claim, "bytes", len(line))
		return
	}
	c.log.Warn("worker-stream: ignoring a malformed frame", "claim", c.claim, "error", paneuser.CutText(err.Error()))
}

func (c *Conn) dispatch(frame shimwire.Frame) {
	switch frame := frame.(type) {
	case shimwire.AgentStart:
		c.events.push(TurnStart{Claim: c.claim})
	case shimwire.AgentEnd:
		c.events.push(TurnEnd{Claim: c.claim, Terminal: frame.Terminal()})
	case shimwire.ToolExecutionStart:
		c.events.push(ToolStep{Claim: c.claim, Tool: paneuser.CutText(frame.ToolName), CallID: paneuser.CutText(frame.ToolCallID),
			ArgsBytes: len(frame.Args), ArgsHash: stepArgsHash(frame.Args), ConnSequence: c.seq})
	case shimwire.ToolExecutionEnd:
		c.events.push(ToolStep{Claim: c.claim, Tool: paneuser.CutText(frame.ToolName), CallID: paneuser.CutText(frame.ToolCallID),
			End: true, ConnSequence: c.seq})
	case shimwire.Response:
		c.answer(frame.ID, frame)
	case shimwire.Raw:
		switch frame.Type {
		case "extension_error":
			var event struct {
				ExtensionPath string `json:"extensionPath"`
				Event         string `json:"event"`
				Error         string `json:"error"`
			}
			_ = json.Unmarshal(frame.JSON, &event)
			c.log.Warn("worker-stream: an extension of the worker's Oh My Pi failed", append([]any{"claim", c.claim},
				paneuser.CutAttrs("extension", event.ExtensionPath, "event", event.Event, "error", event.Error)...)...)
		case "message_end":
			if event, ok := c.messageEnd(frame.JSON); ok {
				c.events.push(event)
			}
		}
	case shimwire.AgentSecretsEnrollmentResult:
		c.answer(frame.ID, frame)
	case shimwire.AgentSecretsTokenResult:
		c.answer(frame.ID, frame)
	case shimwire.ReadUnpushedResult:
		c.answer(frame.ID, frame)
	case shimwire.WorkspaceWorkResult:
		c.answer(frame.ID, frame)
	case shimwire.ModelTotalsResult:
		c.answer(frame.ID, frame)
	case shimwire.ModelTotalsFinal:
		if err := frame.Validate(); err != nil {
			c.log.Warn("worker-stream: dropped a model_totals_final frame that is not valid", "claim", c.claim, "error", err)
			return
		}
		c.events.push(FinalTotals{Claim: c.claim, Generation: c.generation, Totals: cutTotals(frame.Totals)})
	}
}

func stepArgsHash(args []byte) string {
	if len(args) == 0 {
		return ""
	}
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:8])
}

// envoyCardType is the customType pi-envoy writes each Envoy card it hands its host under
// (packages/pi-envoy's handCard), and the Claude Code bridge writes the card it takes under.
const envoyCardType = "envoy-message"

// messageEnd is the event a message_end read on this connection makes, read in one pass over the
// frame: an Envoy card's (CardTaken), or an assistant message's (answeredBy); any other message,
// or a frame that is not the shape Oh My Pi writes (internal/testbin's omp frames,
// omp://rpc.md), makes none. A card names its Envoy message by message.details.event_id; one
// that names none (a local notice pi-envoy writes under the same type) makes none.
func (c *Conn) messageEnd(raw json.RawMessage) (Event, bool) {
	var frame struct {
		Message struct {
			Role       string `json:"role"`
			CustomType string `json:"customType"`
			Details    struct {
				EventID string `json:"event_id"`
			} `json:"details"`
			Provider   string `json:"provider"`
			Model      string `json:"model"`
			StopReason string `json:"stopReason"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return nil, false
	}
	m := frame.Message
	if m.Role == "custom" {
		if m.CustomType != envoyCardType || m.Details.EventID == "" {
			return nil, false
		}
		return CardTaken{Claim: c.claim, EventID: paneuser.CutText(m.Details.EventID)}, true
	}
	return c.answeredBy(m.Role, m.Provider, m.Model, m.StopReason)
}

// answeredBy is the Answered an assistant message_end read on this connection makes, under the
// connection's claim and the generation its hello was registered for: an assistant message whose
// message.model is set and is not shimwire.SyntheticModel. A user's message, a tool's result and a
// message no model wrote answer nothing.
func (c *Conn) answeredBy(role, provider, model, stopReason string) (Event, bool) {
	if role != "assistant" || model == "" || model == shimwire.SyntheticModel {
		return nil, false
	}
	var unstorable []string
	if strings.ContainsRune(provider, 0) {
		unstorable = append(unstorable, "message.provider")
	}
	if strings.ContainsRune(model, 0) {
		unstorable = append(unstorable, "message.model")
	}
	answered := Answered{Claim: c.claim, Generation: c.generation, StopReason: paneuser.CutText(stopReason)}
	if len(unstorable) > 0 {
		c.log.Warn("worker-stream: dropped the model a message_end named: it holds U+0000, which no store can keep",
			"claim", c.claim, "field", strings.Join(unstorable, " and "))
		return answered, true
	}
	answered.Provider, answered.Model = paneuser.CutText(provider), paneuser.CutText(model)
	return answered, true
}

// answer hands a frame that answers a request — Oh My Pi's response, or a result the shim
// answered itself — to the request waiting on its id; one nobody waits on any longer (its request
// timed out, or an earlier connection sent it and the shim's backlog replayed the answer) is
// dropped.
func (c *Conn) answer(id string, frame shimwire.Frame) {
	c.mu.Lock()
	answer, waiting := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if waiting {
		answer <- frame
	}
}

func (c *Conn) finish() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	close(c.done)
}

type connWriter struct {
	nc      net.Conn
	timeout time.Duration
}

var _ shimwire.ContextWriter = connWriter{}

var aLongTimeAgo = time.Unix(1, 0)

func (w connWriter) WriteContext(ctx context.Context, p []byte) (int, error) {
	if ctx.Err() != nil {
		return 0, context.Cause(ctx)
	}
	if err := w.nc.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrClosed, err)
	}
	if ctx.Done() == nil {
		return w.closeOnError(w.nc.Write(p))
	}
	cutDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cutDone)
		_ = w.nc.SetWriteDeadline(aLongTimeAgo)
	})
	n, err := w.nc.Write(p)
	if !stop() {
		<-cutDone
		if err != nil {
			w.nc.Close()
			return n, fmt.Errorf("%w: the write was cut: %w", ErrClosed, context.Cause(ctx))
		}
	}
	return w.closeOnError(n, err)
}

func (w connWriter) Write(p []byte) (int, error) {
	return w.WriteContext(context.Background(), p)
}

func (w connWriter) closeOnError(n int, err error) (int, error) {
	if err != nil {
		w.nc.Close()
		return n, fmt.Errorf("%w: %w", ErrClosed, err)
	}
	return n, nil
}

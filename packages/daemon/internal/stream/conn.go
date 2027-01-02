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

// RefusedError is the far side's refusal of a command. Frame is the type of the frame that carried
// it, and is empty where the daemon itself judged the answer a refusal.
type RefusedError struct {
	Claim   claim.Token
	Command string
	Frame   string
	Reason  string
	Outcome runtime.Outcome
}

func (c *Conn) refusal(command, reason, code string) *RefusedError {
	refused := &RefusedError{Claim: c.claim, Command: command, Frame: shimwire.TypeResponse, Reason: paneuser.CutText(reason)}
	if command == shimwire.TypePrompt {
		refused.Outcome = c.promptRefusal(refused.Reason, code)
	}
	return refused
}

func (c *Conn) resultRefusal(result shimwire.Frame, command, reason string) *RefusedError {
	return &RefusedError{Claim: c.claim, Command: command, Frame: result.FrameType(), Reason: paneuser.CutText(reason)}
}

func (e *RefusedError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("worker-stream: %s refused %s", e.Claim, e.Command)
	}
	return fmt.Sprintf("worker-stream: %s refused %s: %s", e.Claim, e.Command, e.Reason)
}

func (e *RefusedError) RefusalReason() string { return e.Reason }

func (e *RefusedError) RefusalFrame() string { return e.Frame }

func (e *RefusedError) RefusalOutcome() runtime.Outcome { return e.Outcome }

func (e *RefusedError) Is(target error) bool {
	switch target {
	case runtime.ErrPromptRefused:
		return e.Command == shimwire.TypePrompt
	case runtime.ErrTokenRefused:
		return e.Command == shimwire.TypeAgentSecretsToken
	}
	return false
}

func PromptRefusalOutcome(code string) runtime.Outcome {
	switch code {
	case shimwire.CodeSessionBusy:
		return runtime.OutcomeAgentBusy
	case "":
		return runtime.OutcomeUnrecognised
	}
	return runtime.OutcomePromptRefused
}

func (c *Conn) promptRefusal(reason, code string) runtime.Outcome {
	if code == "" {
		c.logCodeless(reason)
	}
	return PromptRefusalOutcome(code)
}

const codelessEvery = time.Minute

func (c *Conn) logCodeless(reason string) {
	c.mu.Lock()
	now := time.Now()
	if !c.codelessAt.IsZero() && now.Sub(c.codelessAt) < codelessEvery {
		c.codelessUnlogged++
		c.mu.Unlock()
		return
	}
	unlogged := c.codelessUnlogged
	c.codelessAt, c.codelessUnlogged = now, 0
	c.mu.Unlock()
	c.log.Warn("worker-stream: the agent refused a prompt with no machine-readable code, so it is an answered failure, "+
		"charged nothing, unless the daemon's record or the agent's get_state shows it in a turn, which makes it busy: "+
		"Legion reads a busy answer from code session_busy and never from a refusal's words (dispatch://INFRA-3538)",
		"claim", c.claim, "error", reason, "agent", fmt.Sprintf("RPC protocol v%d, release not named by the hello", protocolVersion),
		"unloggedSinceLast", unlogged)
}

const protocolVersion = 2

type Conn struct {
	seq            uint64
	generation     uint64
	modelTotals    bool
	taskScopeEnded bool
	claim          claim.Token
	nc             net.Conn
	writer         *shimwire.Writer
	rpcTimeout     time.Duration
	log            *slog.Logger
	events         *eventQueue
	firstReplyAt   time.Time
	lastAnswerAt   time.Time

	releaseHello       func()
	permit             *runtime.HelloPermit
	recordTaskScopeEnd func(context.Context, claim.Token, uint64, int) error

	mu                sync.Mutex
	pending           map[string]pendingRequest
	acked             *ackedPrompt
	sent              map[string]struct{}
	unanswered        map[string]string
	closed            bool
	done              chan struct{}
	workspaceUnread   error
	workspaceAsking   chan struct{}
	workspaceAnswered bool
	codelessAt        time.Time
	codelessUnlogged  int

	negotiation chan struct{}
	negotiated  bool
}

type pendingRequest struct {
	answer     chan shimwire.Frame
	deliveryID string
}

type modelTotalsReply struct {
	shimwire.ModelTotalsResult
	stableSince time.Time
	observedAt  time.Time
}

type ackedPrompt struct {
	requestID  string
	deliveryID string
}

func newConn(nc net.Conn, token claim.Token, rpcTimeout time.Duration, log *slog.Logger, events *eventQueue) *Conn {
	c := &Conn{
		claim:           token,
		nc:              nc,
		rpcTimeout:      rpcTimeout,
		log:             log,
		events:          events,
		pending:         map[string]pendingRequest{},
		sent:            map[string]struct{}{},
		unanswered:      map[string]string{},
		done:            make(chan struct{}),
		workspaceAsking: make(chan struct{}, 1),
		negotiation:     make(chan struct{}, 1),
	}
	c.writer = shimwire.NewWriter(connWriter{nc: nc, timeout: rpcTimeout, disconnect: c.closeSocket})
	return c
}

func (c *Conn) closeSocket() {
	if c.releaseHello != nil {
		c.releaseHello()
	}
	_ = c.nc.Close()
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
	if _, err := c.call(ctx, shimwire.NegotiateProtocol{ID: id, ProtocolVersion: protocolVersion}, id, ""); err != nil {
		return err
	}
	c.negotiated = true
	return nil
}

func (c *Conn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	if send.Delivery == "" {
		return fmt.Errorf("worker-stream: %s: a prompt needs a delivery id, the one thing the shim dedupes a retry on", c.claim)
	}
	if runtime.SendDelivery(send.ID) != send.Delivery {
		return fmt.Errorf("worker-stream: %s: send %q does not name its delivery %s", c.claim, send.ID, send.Delivery)
	}
	if err := c.Negotiate(ctx); err != nil {
		return err
	}
	_, err := c.call(ctx, shimwire.Prompt{ID: send.ID, DeliveryID: send.Delivery, Message: message, TaskLaunch: send.TaskLaunch}, send.ID, send.Delivery)
	var written *writtenError
	if errors.As(err, &written) {
		if unansweredWait(err) {
			return fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, err)
		}
		if errors.Is(err, ErrClosed) {
			return fmt.Errorf("%w: %w", runtime.ErrPromptWritten, err)
		}
	}
	return err
}

func (c *Conn) TaskScopeEnded(ctx context.Context) bool {
	select {
	case <-c.done:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.taskScopeEnded
}

func (c *Conn) recordScopeEnd() {
	peer, ok := any(c).(runtime.TaskScopeConn)
	if !ok || c.recordTaskScopeEnd == nil {
		c.closeSocket()
		return
	}
	pid, generation, err := peer.TaskScopePeer()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), c.rpcTimeout)
		defer cancel()
		err = c.recordTaskScopeEnd(ctx, c.claim, generation, pid)
	}
	if err != nil {
		c.log.Warn("worker-stream: could not record the task process scope ending", "claim", c.claim, "error", err)
		c.closeSocket()
		return
	}
	c.mu.Lock()
	c.taskScopeEnded = true
	c.mu.Unlock()
	if err := c.writer.WriteLine([]byte(shimwire.TaskScopeRecordedJSON)); err != nil {
		c.closeSocket()
	}
}

func (c *Conn) Sequence() uint64 { return c.seq }

// Generation is the run of the claim whose shim opened this connection.
func (c *Conn) Generation() uint64 { return c.generation }

func (c *Conn) GetState(ctx context.Context) (runtime.ConnState, error) {
	if err := c.Negotiate(ctx); err != nil {
		return runtime.ConnState{}, err
	}
	id := rand.Text()
	response, err := c.call(ctx, shimwire.GetState{ID: id}, id, "")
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
	return runtime.ConnState{IsStreaming: *data.IsStreaming}, nil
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
	response, err := c.callWithin(ctx, frame, id, "", bound)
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
	answer, err := c.request(ctx, frame, id, "", timeout+c.rpcTimeout)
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
			return runtime.WorkspaceWork{}, c.resultRefusal(answer, shimwire.TypeWorkspaceWork, refused)
		}
		return work, nil
	case shimwire.Response:
		if !answer.Success {
			refused := c.refusal(shimwire.TypeWorkspaceWork, answer.Error, answer.Code)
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

type secretSocketKey struct{}

func (c *Conn) AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error {
	if p := runtime.HelloPermitFrom(ctx); p != c.permit || p != nil && !p.UseContext(ctx, p.Claim, p.Generation, func() {}) {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return runtime.ErrTokenRefused
	}
	ctx = context.WithValue(ctx, secretSocketKey{}, c)
	id := rand.Text()
	frame := shimwire.AgentSecretsEnrollment{ID: id, EnrollmentID: enrollmentID}
	if err := frame.Validate(); err != nil {
		return fmt.Errorf("worker-stream: %s: %w", c.claim, err)
	}
	answer, err := c.request(ctx, frame, id, "", c.rpcTimeout)
	if err != nil {
		return err
	}
	switch answer := answer.(type) {
	case shimwire.AgentSecretsEnrollmentResult:
		if answer.OK {
			return nil
		}
		return c.resultRefusal(answer, shimwire.TypeAgentSecretsEnrollment, answer.Error)
	case shimwire.Response:
		if !answer.Success {
			return c.refusal(shimwire.TypeAgentSecretsEnrollment, answer.Error, answer.Code)
		}
	}
	return fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeAgentSecretsEnrollment, answer.FrameType())
}

func (c *Conn) AgentSecretsToken(ctx context.Context) (string, error) {
	if p := runtime.HelloPermitFrom(ctx); p != c.permit || p != nil && !p.UseContext(ctx, p.Claim, p.Generation, func() {}) {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		return "", runtime.ErrTokenRefused
	}
	ctx = context.WithValue(ctx, secretSocketKey{}, c)
	id := rand.Text()
	answer, err := c.request(ctx, shimwire.AgentSecretsToken{ID: id}, id, "", c.rpcTimeout)
	if err != nil {
		return "", err
	}
	switch answer := answer.(type) {
	case shimwire.AgentSecretsTokenResult:
		if answer.OK {
			return answer.PodToken, nil
		}
		return "", c.resultRefusal(answer, shimwire.TypeAgentSecretsToken, answer.Error)
	case shimwire.Response:
		if !answer.Success {
			return "", c.refusal(shimwire.TypeAgentSecretsToken, answer.Error, answer.Code)
		}
	}
	return "", fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeAgentSecretsToken, answer.FrameType())
}

// ModelTotals reads the authenticated launch's totals and the interval that
// the ordered stream proves they cover.
func (c *Conn) ModelTotals(ctx context.Context) (runtime.LaunchTotals, error) {
	if !c.modelTotals {
		return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s %s: %w", c.claim, shimwire.TypeModelTotals, ErrNoModelTotals)
	}
	id := rand.Text()
	answer, err := c.request(ctx, shimwire.ModelTotals{ID: id}, id, "", 0)
	if err != nil {
		return runtime.LaunchTotals{}, err
	}
	switch answer := answer.(type) {
	case modelTotalsReply:
		if err := answer.Validate(); err != nil {
			return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
		}
		totals := runtime.LaunchTotals{Generation: c.generation, StableSince: answer.stableSince, ObservedAt: answer.observedAt}
		if !answer.OK {
			return totals, c.resultRefusal(answer, shimwire.TypeModelTotals, answer.Error)
		}
		totals.Totals = cutTotals(*answer.Totals)
		return totals, nil
	case shimwire.Response:
		if !answer.Success {
			return runtime.LaunchTotals{Generation: c.generation}, c.refusal(shimwire.TypeModelTotals, answer.Error, answer.Code)
		}
	}
	return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeModelTotals, answer.FrameType())
}

func (c *Conn) markFirstReply() {
	if c.firstReplyAt.IsZero() {
		c.firstReplyAt = time.Now()
	}
}

func cutTotals(totals shimwire.Totals) shimwire.Totals {
	totals.SetModel = paneuser.CutText(totals.SetModel)
	for i := range totals.Counts {
		totals.Counts[i].Model = paneuser.CutText(totals.Counts[i].Model)
	}
	return totals
}

func (c *Conn) call(ctx context.Context, frame shimwire.Frame, id, deliveryID string) (shimwire.Response, error) {
	return c.callWithin(ctx, frame, id, deliveryID, c.rpcTimeout)
}

func (c *Conn) callWithin(ctx context.Context, frame shimwire.Frame, id, deliveryID string, bound time.Duration) (shimwire.Response, error) {
	answer, err := c.request(ctx, frame, id, deliveryID, bound)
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
		return shimwire.Response{}, c.refusal(command, response.Error, response.Code)
	}
	return response, nil
}

func (c *Conn) request(ctx context.Context, frame shimwire.Frame, id, deliveryID string, bound time.Duration) (shimwire.Frame, error) {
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
	c.pending[id] = pendingRequest{answer: answer, deliveryID: deliveryID}
	if deliveryID != "" {
		c.sent[id] = struct{}{}
		c.acked = nil
	}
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
		return c.waitEnded(frame, id, deliveryID, answer, fmt.Errorf("%w before it was answered", ErrClosed))
	case <-ctx.Done():
		return c.waitEnded(frame, id, deliveryID, answer, context.Cause(ctx))
	}
}

func (c *Conn) waitEnded(frame shimwire.Frame, id, deliveryID string, answer <-chan shimwire.Frame, cause error) (shimwire.Frame, error) {
	c.mu.Lock()
	_, waiting := c.pending[id]
	if waiting {
		delete(c.pending, id)
		if deliveryID != "" && unansweredWait(cause) {
			c.unanswered[id] = deliveryID
		}
	}
	c.mu.Unlock()
	if !waiting {
		return <-answer, nil
	}
	return nil, &writtenError{fmt.Errorf("worker-stream: %s %s: %w", c.claim, frame.FrameType(), cause)}
}

func unansweredWait(err error) bool {
	return errors.Is(err, runtime.ErrNoAnswer) || errors.Is(err, context.DeadlineExceeded)
}

type writtenError struct{ err error }

func (e *writtenError) Error() string { return e.err.Error() }

func (e *writtenError) Unwrap() error { return e.err }

func (c *Conn) write(frame shimwire.Frame) error {
	return c.writeWithin(context.Background(), frame)
}

func (c *Conn) writeWithin(ctx context.Context, frame shimwire.Frame) error {
	if err := c.writer.WriteFrameContext(ctx, frame); err != nil {
		return fmt.Errorf("worker-stream: %s %s: %w", c.claim, frame.FrameType(), err)
	}
	return nil
}

// AckTurnEnd tells the shim that the daemon has recorded its turn ends numbered up to turnEnd,
// so it holds them no longer to send again after a reconnect.
func (c *Conn) AckTurnEnd(ctx context.Context, turnEnd uint64) error {
	return c.writeWithin(ctx, shimwire.TurnEndAck{TurnEnd: turnEnd})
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
			if frame.FrameType() == shimwire.TaskScopeEndedFrame {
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
		c.permit.Use(c.claim, c.generation, func() {
			c.events.push(TurnStart{Permit: c.permit, Claim: c.claim, DeliveryID: paneuser.CutText(frame.DeliveryID)})
		})
	case shimwire.AgentEnd:
		c.permit.Use(c.claim, c.generation, func() {
			c.mu.Lock()
			c.acked = nil
			c.mu.Unlock()
			c.events.push(TurnEnd{Permit: c.permit, Claim: c.claim, Number: frame.TurnEnd, Generation: c.generation})
		})
	case shimwire.ToolExecutionStart:
		c.events.push(ToolStep{Claim: c.claim, Tool: paneuser.CutText(frame.ToolName), CallID: paneuser.CutText(frame.ToolCallID),
			ArgsBytes: len(frame.Args), ArgsHash: stepArgsHash(frame.Args), ConnSequence: c.seq})
	case shimwire.ToolExecutionEnd:
		c.events.push(ToolStep{Claim: c.claim, Tool: paneuser.CutText(frame.ToolName), CallID: paneuser.CutText(frame.ToolCallID),
			End: true, ConnSequence: c.seq})
	case shimwire.PromptResult:
		if delivery := runtime.SendDelivery(frame.ID); delivery != "" {
			event := PromptResult{
				Claim: c.claim, DeliveryID: paneuser.CutText(delivery), SendID: paneuser.CutText(frame.ID), AgentInvoked: frame.AgentInvoked,
				Status: frame.Status, Error: paneuser.CutText(frame.Reason()), TurnSequence: frame.TurnSequence, Generation: c.generation,
			}
			if frame.Error != nil {
				event.Retryable = frame.Error.Retryable
				event.HTTPStatus = frame.Error.HTTPStatus
				event.Provider = paneuser.CutText(frame.Error.Provider)
				event.Model = paneuser.CutText(frame.Error.Model)
				event.Code = paneuser.CutText(frame.Error.Code)
			}
			if !frame.AgentInvoked {
				event.Outcome = runtime.OutcomeNoTurnRun
				if frame.Error != nil && event.Code == "" {
					c.logCodeless(event.Error)
				}
				if PromptRefusalOutcome(event.Code) == runtime.OutcomeAgentBusy {
					event.Outcome = runtime.OutcomeAgentBusy
				}
			}
			c.events.push(event)
		}
	case shimwire.Response:
		c.answer(frame)
	case shimwire.Raw:
		switch frame.Type {
		case shimwire.TaskScopeEndedFrame:
			if string(frame.JSON) == shimwire.TaskScopeEndedJSON {
				c.recordScopeEnd()
			}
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
			if answered, ok := c.answeredBy(frame.JSON); ok {
				c.lastAnswerAt = time.Now()
				c.events.push(answered)
			}
		}
	case shimwire.AgentSecretsEnrollmentResult:
		c.answerShim(frame.ID, frame)
	case shimwire.AgentSecretsTokenResult:
		c.answerShim(frame.ID, frame)
	case shimwire.ReadUnpushedResult:
		c.answerShim(frame.ID, frame)
	case shimwire.WorkspaceWorkResult:
		c.answerShim(frame.ID, frame)
	case shimwire.ModelTotalsResult:
		observedAt := time.Now()
		stableSince := c.totalsStableSince()
		if frame.StableFor > 0 && !c.firstReplyAt.IsZero() {
			workerBound := observedAt.Add(-frame.StableFor)
			if workerBound.Before(c.firstReplyAt) {
				workerBound = c.firstReplyAt
			}
			if workerBound.Before(stableSince) {
				stableSince = workerBound
			}
		}
		c.answerShim(frame.ID, modelTotalsReply{ModelTotalsResult: frame, stableSince: stableSince, observedAt: observedAt})
	case shimwire.ModelTotalsFinal:
		if err := frame.Validate(); err != nil {
			c.log.Warn("worker-stream: dropped a model_totals_final frame that is not valid", "claim", c.claim, "error", err)
			return
		}
		c.events.push(FinalTotals{Claim: c.claim, Generation: c.generation, Totals: cutTotals(frame.Totals),
			StableSince: c.totalsStableSince(), ObservedAt: time.Now()})
	}
}

func (c *Conn) totalsStableSince() time.Time {
	if !c.firstReplyAt.IsZero() && c.lastAnswerAt.After(c.firstReplyAt) {
		return c.lastAnswerAt
	}
	return c.firstReplyAt
}

func stepArgsHash(args []byte) string {
	if len(args) == 0 {
		return ""
	}
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:8])
}

func (c *Conn) answeredBy(raw json.RawMessage) (Answered, bool) {
	var frame struct {
		Message struct {
			Role     string `json:"role"`
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return Answered{}, false
	}
	m := frame.Message
	if m.Role != "assistant" || m.Model == "" || m.Model == shimwire.SyntheticModel {
		return Answered{}, false
	}
	var unstorable []string
	if strings.ContainsRune(m.Provider, 0) {
		unstorable = append(unstorable, "message.provider")
	}
	if strings.ContainsRune(m.Model, 0) {
		unstorable = append(unstorable, "message.model")
	}
	answered := Answered{Claim: c.claim, Generation: c.generation, ConnSequence: c.seq}
	if len(unstorable) > 0 {
		c.log.Warn("worker-stream: dropped the model a message_end named: it holds U+0000, which no store can keep",
			"claim", c.claim, "field", strings.Join(unstorable, " and "))
		return answered, true
	}
	answered.Provider, answered.Model = paneuser.CutText(m.Provider), paneuser.CutText(m.Model)
	return answered, true
}

func (c *Conn) answerShim(id string, frame shimwire.Frame) {
	c.mu.Lock()
	request, waiting := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if waiting {
		c.markFirstReply()
		request.answer <- frame
	}
}

func (c *Conn) answer(response shimwire.Response) {
	c.mu.Lock()
	request, waiting := c.pending[response.ID]
	_, sentHere := c.sent[response.ID]
	waitedOut, ranOut := c.unanswered[response.ID]
	var late *ackedPrompt
	var earlier, unanswered string
	refusal := response.Command == shimwire.TypePrompt && !response.Success
	switch {
	case waiting:
		delete(c.pending, response.ID)
		if request.deliveryID != "" && response.Command == shimwire.TypePrompt && response.Success {
			c.acked = &ackedPrompt{requestID: response.ID, deliveryID: request.deliveryID}
		}
	case refusal && c.acked != nil && c.acked.requestID == response.ID:
		late, c.acked = c.acked, nil
	case refusal && ranOut:
		delete(c.unanswered, response.ID)
		unanswered = waitedOut
	case refusal && !sentHere:
		earlier = runtime.SendDelivery(response.ID)
	}
	c.mu.Unlock()

	switch {
	case waiting:
		c.markFirstReply()
		request.answer <- response
	case late != nil:
		reason := paneuser.CutText(response.Error)
		c.log.Warn("worker-stream: prompt refused after its acknowledgement", append([]any{
			"claim", c.claim, "deliveryId", late.deliveryID, "error", reason}, paneuser.CutAttrs("code", response.Code)...)...)
		c.events.push(LateRefusal{Claim: c.claim, DeliveryID: late.deliveryID, SendID: paneuser.CutText(response.ID), Error: reason,
			Outcome: c.promptRefusal(reason, response.Code), ConnSequence: c.seq})
	case earlier != "":
		reason, delivery := paneuser.CutText(response.Error), paneuser.CutText(earlier)
		c.log.Warn("worker-stream: a refusal replayed from an earlier connection names its delivery", append([]any{
			"claim", c.claim, "deliveryId", delivery, "replayed", true, "error", reason}, paneuser.CutAttrs("code", response.Code)...)...)
		c.events.push(LateRefusal{Claim: c.claim, DeliveryID: delivery, SendID: paneuser.CutText(response.ID), Error: reason,
			Outcome: c.promptRefusal(reason, response.Code), Replayed: true, ConnSequence: c.seq})
	case unanswered != "":
		reason, delivery := paneuser.CutText(response.Error), paneuser.CutText(unanswered)
		c.log.Warn("worker-stream: prompt refused after its send's wait ran out", append([]any{
			"claim", c.claim, "deliveryId", delivery, "replayed", false, "error", reason}, paneuser.CutAttrs("code", response.Code)...)...)
		c.events.push(LateRefusal{Claim: c.claim, DeliveryID: delivery, SendID: paneuser.CutText(response.ID), Error: reason,
			Outcome: c.promptRefusal(reason, response.Code), Unanswered: true, ConnSequence: c.seq})
	case refusal:
		c.log.Warn("worker-stream: refusal for a prompt request this connection is not waiting on", append([]any{
			"claim", c.claim, "error", paneuser.CutText(response.Error)}, paneuser.CutAttrs("request", response.ID)...)...)
	}
}

func (c *Conn) finish() {
	c.mu.Lock()
	c.closed = true
	c.acked = nil
	c.mu.Unlock()
	close(c.done)
}

type connWriter struct {
	nc         net.Conn
	timeout    time.Duration
	disconnect func()
}

func (w connWriter) closeSocket() {
	if w.disconnect != nil {
		w.disconnect()
	} else {
		_ = w.nc.Close()
	}
}

var _ shimwire.ContextWriter = connWriter{}

var aLongTimeAgo = time.Unix(1, 0)

func (w connWriter) WriteContext(ctx context.Context, p []byte) (int, error) {
	if ctx.Err() != nil {
		return 0, context.Cause(ctx)
	}
	var n int
	var failed bool
	write := func() error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		var err error
		n, err = w.writeActive(ctx, p)
		failed = err != nil
		return err
	}
	var err error
	if c, ok := ctx.Value(secretSocketKey{}).(*Conn); ok && c.permit != nil {
		// The frame writer already owns its slot. Release the row and
		// admission before disconnecting or waiting for a response.
		err = runtime.WriteSecret(ctx, c.permit, write)
	} else {
		err = write()
	}
	if failed {
		w.closeSocket()
		err = errors.Join(ErrClosed, err)
	}
	if err != nil && n == len(p) && len(p) != 0 {
		if _, secret := ctx.Value(secretSocketKey{}).(*Conn); secret {
			err = errors.Join(runtime.ErrSecretFrameWritten, err)
		}
	}
	return n, err
}

func (w connWriter) writeActive(ctx context.Context, p []byte) (int, error) {
	if err := w.nc.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrClosed, err)
	}
	if ctx.Done() == nil {
		return w.nc.Write(p)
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
			return n, fmt.Errorf("%w: the write was cut: %w", ErrClosed, context.Cause(ctx))
		}
	}
	return n, err
}

func (w connWriter) Write(p []byte) (int, error) {
	return w.WriteContext(context.Background(), p)
}

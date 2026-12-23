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
	// ErrClosed is the transport failing under a request: the connection closed before the
	// answer came, or a write to it failed. It is never an acknowledgement and never a refusal.
	ErrClosed = errors.New("worker stream closed")
	// ErrNoModelTotals is a read of a launch's model totals on a connection whose hello did not say
	// that its shim counts them. An older shim would forward the frame to its harness. A stand-in
	// shim would not answer it. So the read fails at once and writes nothing.
	ErrNoModelTotals = errors.New("the shim's hello did not offer its launch's model totals")
)

// RefusedError is the far side answering a request with a refusal — OMP's `{success:false}`, or
// a shim's failed enrollment, token read or workspace read. The connection is fine; the agent said
// no.
//
// A refused prompt is runtime.ErrPromptRefused and a refused token request
// runtime.ErrTokenRefused. No other refusal is either — a refused negotiation ahead of the
// prompt, a refused get_state — so the match is on the command rather than an unconditional
// Unwrap. OMP's refusal of a workspace read is runtime.ErrShimCannotReadWorkspace through the
// error that wraps it (WorkspaceWork), never through the refusal itself, since the shim's own
// refusal of that read is a refusal of the same command.
//
// Outcome is the member of the closed set (runtime.Outcome) this refusal is, minted here from the
// frame that carried it, since this is where the daemon reads the far side's answer: a refused
// prompt is PromptRefusalOutcome of its code, and every other refusal carries none. Whether it
// charges a budget is supervise.Charges's alone.
type RefusedError struct {
	Claim   claim.Token
	Command string
	Reason  string
	Outcome runtime.Outcome
}

func (c *Conn) refusal(command, reason, code string) *RefusedError {
	refused := &RefusedError{Claim: c.claim, Command: command, Reason: paneuser.CutText(reason)}
	if command == shimwire.TypePrompt {
		refused.Outcome = c.promptRefusal(refused.Reason, code)
	}
	return refused
}

func (e *RefusedError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("worker-stream: %s refused %s", e.Claim, e.Command)
	}
	return fmt.Sprintf("worker-stream: %s refused %s: %s", e.Claim, e.Command, e.Reason)
}

// RefusalReason is the words the far side refused with (runtime.RefusalReason).
func (e *RefusedError) RefusalReason() string { return e.Reason }

// RefusalOutcome is the outcome this refusal was minted as, which the supervisor reads from the
// send's error rather than from its words (runtime.RefusalOutcome).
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

// PromptRefusalOutcome is the outcome a refusal of a prompt is, read from the machine-readable
// code beside it: runtime.OutcomeAgentBusy where the code is shimwire.CodeSessionBusy, the agent
// saying it is busy (each refusal that code covers); runtime.OutcomePromptRefused for any other
// code; and runtime.OutcomeUnrecognised for a refusal with no code, which names nothing the daemon
// can tell apart. It reads both refusal frames of a prompt, before its acknowledgement
// (RefusedError) and after it (LateRefusal).
//
// The refusal's words are never read to decide. They are a sentence for a person, free to change
// with any release of the agent, and an outcome read from them would fail without a sound when
// they did: a busy agent would be retired for being busy. An agent that says it is busy in words
// alone is therefore unrecognised here, and charged (supervise.Charges) unless the daemon's own
// record or the agent's get_state shows it in a turn (supervise's agentRefusalOutcome);
// promptRefusal logs each such refusal so the mismatch is seen.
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
	c.log.Warn("worker-stream: the agent refused a prompt with no machine-readable code, so it is charged unless "+
		"the daemon's record or the agent's get_state shows it in a turn: Legion reads a busy answer from code "+
		"session_busy and never from a refusal's words (dispatch://INFRA-3538)",
		"claim", c.claim, "error", reason, "agent", fmt.Sprintf("RPC protocol v%d, release not named by the hello", protocolVersion),
		"unloggedSinceLast", unlogged)
}

const protocolVersion = 2

// Conn is one claim's live connection: requests out, answers and turn facts back. It satisfies
// runtime.Conn, which is how everything above the stream holds it.
//
// Every request OMP answers is preceded, once per connection, by the protocol negotiation, so a
// holder of a runtime.Conn never has to know the protocol has versions. Each request has one
// context: the caller's, narrowed by the request's bound where it has one. That context bounds the
// whole request: its wait for the writer, its write and its wait for the answer.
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

type ackedPrompt struct {
	requestID  string
	deliveryID string
}

func newConn(nc net.Conn, token claim.Token, rpcTimeout time.Duration, log *slog.Logger, events *eventQueue) *Conn {
	return &Conn{
		claim:           token,
		nc:              nc,
		writer:          shimwire.NewWriter(connWriter{nc: nc, timeout: rpcTimeout}),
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
}

// Negotiate opens protocol v2 on this connection. It is sent once: a connection already
// negotiated answers at once, and one whose negotiation failed tries again on the next call.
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

// Prompt hands OMP a task and returns on its acknowledgement — which is not delivery: OMP
// answers `{success:true}` before the turn starts, and the turn is observed on Events(). OMP
// refusing the prompt is a *RefusedError that is runtime.ErrPromptRefused; every other failure —
// ErrClosed, runtime.ErrNoAnswer, the context, a refused negotiation — is transport and is not.
// A wait that runs out after the prompt's frame was written is runtime.ErrPromptUnanswered as
// well as its own cause: the prompt went out, and Oh My Pi may still run it. A negotiation that
// times out comes before that write and is not. Nor is a bound that runs out while the prompt
// waits for the writer or is written, since the request's bound covers both (request).
func (c *Conn) Prompt(ctx context.Context, deliveryID, message string) (string, error) {
	if deliveryID == "" {
		return "", fmt.Errorf("worker-stream: %s: a prompt needs a delivery id, the one thing the shim dedupes a retry on", c.claim)
	}
	if err := c.Negotiate(ctx); err != nil {
		return "", err
	}
	id := deliveryID + promptIDSeparator + rand.Text()
	_, err := c.call(ctx, shimwire.Prompt{ID: id, DeliveryID: deliveryID, Message: message}, id, deliveryID)
	var written *writtenError
	if errors.As(err, &written) && (errors.Is(err, runtime.ErrNoAnswer) || errors.Is(err, context.DeadlineExceeded)) {
		return id, fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, err)
	}
	return id, err
}

// Sequence is the order the listener registered this connection in (Listener.register).
func (c *Conn) Sequence() uint64 { return c.seq }

const promptIDSeparator = "."

func promptDelivery(requestID string) string {
	at := strings.LastIndex(requestID, promptIDSeparator)
	if at < 0 {
		return ""
	}
	return requestID[:at]
}

// GetState asks OMP whether a turn is running. An answer that does not say is an error, never
// "not streaming": a restart decides between confirming a delivery and re-sending it on this.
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

// Compact shortens Oh My Pi's session context with a handoff (shimwire.Handoff), and never with
// Oh My Pi's `compact`, whose summary request Anthropic's classifier refuses for a long Claude
// session (dispatch://INFRA-5798). The shim answers nothing of it and forwards it as it forwards
// a prompt, so the answer is Oh My Pi's own `response` to the command, read by handoffResult.
// `success: false` is a handoff Oh My Pi refused — one asked for while a turn runs, a session with
// nothing to hand off, a model call that failed — which is a *RefusedError carrying Oh My Pi's
// reason (runtime.RefusalReason reads the words).
//
// The wait is the request's own bound rather than the RPC timeout: Oh My Pi answers only once
// the session's model has written the document over the whole transcript.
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

// Shutdown asks the shim to end OMP: SIGTERM, then SIGKILL once the shim's grace runs out. The
// shim acts on the frame itself and answers nothing (internal/shim); whether the process ended is
// the runtime's to observe.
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

// WorkspaceWork asks the shim whether the workspace it runs in holds work that no branch or tag on
// origin holds, leaving out mergedHeads, the final heads of the issue's merged pull requests, and
// their ancestors (shimwire.WorkspaceWork.MergedHeads). The shim runs its jj reads within timeout;
// the answer is awaited for that plus the RPC timeout, the round trip. A frame the wire refuses,
// more heads than shimwire.MaxWorkspaceWorkMergedHeads or a head that is not a commit id among
// them, is the read's error and is not sent. A shim built before the heads ignores them.
//
// A shim that knows the read and cannot make it answers `ok: false` in its own result frame: a
// *RefusedError with the shim's words, a read that could not be made, which the next call asks
// again. A shim built before the read sends the frame on to OMP, which refuses a command it does
// not know in a `response` frame. That frame type, and never the words in it, says that this
// connection's shim cannot read the workspace: the error is runtime.ErrShimCannotReadWorkspace,
// and wraps a *RefusedError with OMP's words (runtime.RefusalReason). The connection keeps that
// answer, so each later call returns the same error at once and writes no frame. A new connection
// of the claim is a new Conn, which asks again once. Until an answer says which of the two shims
// this is, one read is in flight on the connection: a later read waits for its answer, and then
// returns the refusal the connection kept or sends its own frame (takeWorkspaceRead).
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
			return runtime.WorkspaceWork{}, c.refusal(shimwire.TypeWorkspaceWork, refused, "")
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

// AgentSecretsEnrollment hands the shim the broker's enrollment id for its pod; the shim writes it
// beside the key and starts the lease renewer, and answers. Bounded by the RPC timeout: a file
// write, not a command.
func (c *Conn) AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error {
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
		return c.refusal(shimwire.TypeAgentSecretsEnrollment, answer.Error, "")
	case shimwire.Response:
		if !answer.Success {
			return c.refusal(shimwire.TypeAgentSecretsEnrollment, answer.Error, answer.Code)
		}
	}
	return fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeAgentSecretsEnrollment, answer.FrameType())
}

// AgentSecretsToken asks the shim to read its projected token again and returns what it read.
// Bounded by the RPC timeout: a file read, not a command. A shim built before the request forwards
// it to OMP, whose unknown-command answer is a refusal like the shim's own.
func (c *Conn) AgentSecretsToken(ctx context.Context) (string, error) {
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
		return "", c.refusal(shimwire.TypeAgentSecretsToken, answer.Error, "")
	case shimwire.Response:
		if !answer.Success {
			return "", c.refusal(shimwire.TypeAgentSecretsToken, answer.Error, answer.Code)
		}
	}
	return "", fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeAgentSecretsToken, answer.FrameType())
}

// ModelTotals reads what the shim counted of its launch's calls, by model, since its harness
// started. The shim answers the frame itself, so no negotiation goes first. The caller's ctx is
// the read's one bound, and no RPC timeout bounds its wait for the answer. Its write also ends at
// the RPC timeout, as every write does. A shim whose hello did not offer its totals fails the read
// at once, with nothing written (ErrNoModelTotals). A peer that forwards the frame anyway gets
// OMP's unknown-command refusal.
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
	case shimwire.ModelTotalsResult:
		if err := answer.Validate(); err != nil {
			return runtime.LaunchTotals{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
		}
		if !answer.OK {
			return runtime.LaunchTotals{}, c.refusal(shimwire.TypeModelTotals, answer.Error, "")
		}
		return runtime.LaunchTotals{Generation: c.generation, Totals: cutTotals(*answer.Totals)}, nil
	case shimwire.Response:
		if !answer.Success {
			return runtime.LaunchTotals{}, c.refusal(shimwire.TypeModelTotals, answer.Error, answer.Code)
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
		select {
		case got := <-answer:
			return got, nil
		default:
		}
		return nil, fmt.Errorf("worker-stream: %s %s: %w before it was answered", c.claim, frame.FrameType(), ErrClosed)
	case <-ctx.Done():
		c.mu.Lock()
		_, still := c.pending[id]
		delete(c.pending, id)
		if still && deliveryID != "" {
			c.unanswered[id] = deliveryID
		}
		c.mu.Unlock()
		if !still {
			return <-answer, nil
		}
		return nil, &writtenError{fmt.Errorf("worker-stream: %s %s: %w", c.claim, frame.FrameType(), context.Cause(ctx))}
	}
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
		c.events.push(TurnStart{Claim: c.claim, DeliveryID: paneuser.CutText(frame.DeliveryID)})
	case shimwire.AgentEnd:
		c.mu.Lock()
		c.acked = nil
		c.mu.Unlock()
		c.events.push(TurnEnd{Claim: c.claim})
	case shimwire.ToolExecutionStart:
		c.events.push(ToolStep{Claim: c.claim, Tool: paneuser.CutText(frame.ToolName), CallID: paneuser.CutText(frame.ToolCallID),
			ArgsBytes: len(frame.Args), ArgsHash: stepArgsHash(frame.Args), ConnSequence: c.seq})
	case shimwire.ToolExecutionEnd:
		c.events.push(ToolStep{Claim: c.claim, Tool: paneuser.CutText(frame.ToolName), CallID: paneuser.CutText(frame.ToolCallID),
			End: true, ConnSequence: c.seq})
	case shimwire.PromptResult:
		if delivery := promptDelivery(frame.ID); delivery != "" {
			event := PromptResult{
				Claim: c.claim, DeliveryID: paneuser.CutText(delivery), AgentInvoked: frame.AgentInvoked, Status: frame.Status, Error: paneuser.CutText(frame.Reason()),
				TurnSequence: frame.TurnSequence, Generation: c.generation,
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
		c.answerShim(frame.ID, frame)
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
	answered := Answered{Claim: c.claim, Generation: c.generation}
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
		request.answer <- frame
	}
}

func (c *Conn) answer(response shimwire.Response) {
	c.mu.Lock()
	request, waiting := c.pending[response.ID]
	_, sentHere := c.sent[response.ID]
	waitedOut, ranOut := c.unanswered[response.ID]
	delete(c.unanswered, response.ID)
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
		unanswered = waitedOut
	case refusal && !sentHere:
		earlier = promptDelivery(response.ID)
	}
	c.mu.Unlock()

	switch {
	case waiting:
		request.answer <- response
	case late != nil:
		reason := paneuser.CutText(response.Error)
		c.log.Warn("worker-stream: prompt refused after its acknowledgement", append([]any{
			"claim", c.claim, "deliveryId", late.deliveryID, "error", reason}, paneuser.CutAttrs("code", response.Code)...)...)
		c.events.push(LateRefusal{Claim: c.claim, DeliveryID: late.deliveryID, Error: reason,
			Outcome: c.promptRefusal(reason, response.Code), ConnSequence: c.seq, Request: paneuser.CutText(response.ID)})
	case earlier != "":
		reason, delivery := paneuser.CutText(response.Error), paneuser.CutText(earlier)
		c.log.Warn("worker-stream: a refusal replayed from an earlier connection names its delivery", append([]any{
			"claim", c.claim, "deliveryId", delivery, "error", reason}, paneuser.CutAttrs("code", response.Code)...)...)
		c.events.push(LateRefusal{Claim: c.claim, DeliveryID: delivery, Error: reason,
			Outcome: c.promptRefusal(reason, response.Code), Replayed: true, ConnSequence: c.seq, Request: paneuser.CutText(response.ID)})
	case unanswered != "":
		reason, delivery := paneuser.CutText(response.Error), paneuser.CutText(unanswered)
		c.log.Warn("worker-stream: prompt refused after its send's wait ran out", append([]any{
			"claim", c.claim, "deliveryId", delivery, "error", reason}, paneuser.CutAttrs("code", response.Code)...)...)
		c.events.push(LateRefusal{Claim: c.claim, DeliveryID: delivery, Error: reason,
			Outcome: c.promptRefusal(reason, response.Code), Unanswered: true, ConnSequence: c.seq, Request: paneuser.CutText(response.ID)})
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
	nc      net.Conn
	timeout time.Duration
}

var _ shimwire.ContextWriter = connWriter{}

var aLongTimeAgo = time.Unix(1, 0)

// WriteContext writes p within the RPC timeout and within ctx, whichever ends first. While p's own
// bytes are written, a cut is armed on ctx. The cut sets a deadline already past, which ends the
// blocked write. A cut write returns ctx's cause and closes the connection, as any failed write
// does. A cut that fires after the write returned is waited for, so its deadline is set before the
// next frame sets its own. A context that can never end arms no cut.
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

// Write writes p within the RPC timeout.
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

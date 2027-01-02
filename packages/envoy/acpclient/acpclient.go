// Package acpclient is the one client Legion speaks the Agent Client Protocol with, version 1,
// over a connection that the caller opens. The worker's shim uses it beside Claude Code, Codex and
// Oh My Pi, on the program's standard input and output; the daemon and Dispatch use it for the Go
// harness, over the gateway's network connection. It lives in the envoy module so that Dispatch
// can import it, beside legionacp, which names Legion's own extension methods.
//
// The rules of this package:
//
//   - It starts no process, stores nothing, and knows no agent program and no Legion rule. The
//     caller gives it an open connection, and a profile of its own for each program reads what
//     differs between programs out of _meta and out of an error's Data.
//   - It never says which turn an update belongs to. Updates outside a turn, and updates of
//     several sessions, can overlap a Prompt. Each reaches Handler.Update with its session ID.
//   - Updates and extension notifications reach the handler one at a time, in the order in which
//     the agent sent them, from one queue, so a slow handler holds back no answer before the queue
//     is full. The queue holds backlogSize of them. When it is full, nothing more of the agent is
//     read until the handler has taken one, so an agent that is faster than the handler waits, and
//     none is dropped.
//   - It reads session/update itself, before the SDK: acp-go-sdk v0.20.0 refuses a notification
//     whose sessionUpdate it does not list (types_gen.go, "no matching variant for union", and
//     client_gen.go, which answers invalid params and never calls the client), and Codex's wake
//     after a background command rests on such kinds. An update of any kind therefore reaches the
//     handler, with the agent's own bytes in Update.Raw.
//   - Nothing it sends is a Legion rule: New is the only call that opens a new session. Load sends
//     one request and nothing else, and a failed load is an error and never becomes a new session.
//   - An error that the agent answered reads with errors.As as *acp.RequestError, with its Data as
//     the agent sent it, also through the errors this package names. A lost connection (ErrLost)
//     and a call that the caller stopped never read as one.
package acpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

// backlogSize is how many updates and extension notifications the queue holds before the agent has to
// wait. It is the size of the SDK's own notification queue (connection.go,
// defaultMaxQueuedNotifications).
const backlogSize = 1024

// readBufferSize and maxReadLine bound one line of the agent's output, as the SDK's reader does.
const (
	readBufferSize = 1 << 20
	maxReadLine    = 10 << 20
)

// Options are what Connect needs beside the connection.
type Options struct {
	// Client is the name and version of the caller, which the agent is told.
	Client acp.Implementation
	// Capabilities are the caller's, and the caller adds its own _meta keys here. This package
	// serves no file-system, terminal or elicitation method of its own: a caller that declares
	// one gets a method-not-found answer for the agent's call, because Handler has no method for
	// it.
	Capabilities acp.ClientCapabilities
	// Cursors asks the agent for cursor_update (session.cursors), which acp-go-sdk v0.20.0 has no
	// capability for.
	Cursors bool
	// Handler gets what the agent sends. Connect refuses a nil Handler.
	Handler Handler
	// Log takes the connection's own diagnostics. A nil Log keeps them.
	Log *slog.Logger
}

// Fault says why an Update has no Typed value. A caller tells a kind that is new to this SDK from
// one it lists and refused, and both from an envelope it could not read at all.
type Fault int

const (
	// FaultNone means Typed is set.
	FaultNone Fault = iota
	// FaultEnvelope means the params are not a readable session/update envelope: SessionID and
	// Kind are what could be read of them, and may be empty.
	FaultEnvelope
	// FaultContent means this SDK lists Kind and refused the update's content.
	FaultContent
	// FaultKind means this SDK does not list Kind. The agent's bytes are in Raw.
	FaultKind
)

func (f Fault) String() string {
	switch f {
	case FaultNone:
		return "none"
	case FaultEnvelope:
		return "envelope"
	case FaultContent:
		return "content"
	case FaultKind:
		return "kind"
	}
	return fmt.Sprintf("Fault(%d)", int(f))
}

// Update is one session/update as the agent sent it. The package reads SessionID and Kind out of
// it and nothing else: no permission, no end of a turn and no wake is ever read out of an update
// whose kind this SDK does not list.
type Update struct {
	// SessionID is the session the update is about.
	SessionID acp.SessionId
	// Kind is the update's sessionUpdate, also for a kind this SDK does not list.
	Kind string
	// Raw is the notification's params, byte for byte as the agent sent them, for every kind.
	// Its unknown fields and its _meta are the agent's own.
	Raw json.RawMessage
	// Typed is the decoded notification, and nil where Fault says why.
	Typed *acp.SessionNotification
	// Fault is why Typed is nil, and FaultNone where Typed is set.
	Fault Fault
	// Err is the decoder's own answer behind Fault, and nil where Typed is set.
	Err error
}

// Handler gets what the agent sends. Update, and Extension for a notification, are called one at a
// time, in the order in which the agent sent them.
//
// A handler never calls Prompt, Steer, Load or Session.Close. Each of them waits until the
// handler has had what came before its answer, so it would wait for itself.
type Handler interface {
	// Update gets each session/update.
	Update(Update)
	// Permission answers a tool permission request. No person is present.
	Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	// Extension gets each request and notification whose method starts with "_". A request can come
	// while another method of the handler runs. The answer to a notification goes nowhere, and its
	// ctx never ends: what the agent sent before the connection ended is still given.
	Extension(ctx context.Context, method string, params json.RawMessage) (any, *acp.RequestError)
}

// notification is one entry of the queue: an update, or an extension notification.
type notification struct {
	update *Update
	method string
	params json.RawMessage
}

// Conn is a connection to one agent.
type Conn struct {
	csc *acp.ClientSideConnection
	rw  io.ReadWriteCloser
	h   Handler
	log *slog.Logger

	agent    acp.InitializeResponse
	steering bool

	queue chan notification

	mu        sync.Mutex
	cond      *sync.Cond
	arrived   uint64
	delivered uint64
	err       error

	endOnce sync.Once
	ended   chan struct{}
	drained chan struct{}
}

// Connect sends initialize on rw and returns once the agent has answered it. It fails where the
// agent answers a protocol version other than the one this package speaks.
func Connect(ctx context.Context, rw io.ReadWriteCloser, o Options) (*Conn, error) {
	if o.Handler == nil {
		return nil, errors.New("acpclient: Options.Handler is nil")
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	c := &Conn{
		rw:    rw,
		h:     o.Handler,
		log:   log,
		queue: make(chan notification, backlogSize),
		ended: make(chan struct{}),

		drained: make(chan struct{}),
	}
	c.cond = sync.NewCond(&c.mu)

	// The agent's lines reach the SDK through this pipe, without the notifications that split
	// takes.
	toSDK, fromSplit := io.Pipe()
	c.csc = acp.NewClientSideConnection(c, agentInput{c, o.Cursors}, toSDK)
	c.csc.SetLogger(log)

	go c.split(rw, fromSplit)
	go c.deliver()
	go func() {
		<-c.csc.Done()
		// The SDK can end by itself, and then nothing reads the pipe: end it, or split blocks on
		// its next write for ever.
		_ = toSDK.CloseWithError(errConnEnded)
		c.end(nil)
	}()

	client := o.Client
	resp, err := request(ctx, c, func(ctx context.Context) (acp.InitializeResponse, error) {
		return c.csc.Initialize(ctx, acp.InitializeRequest{
			ProtocolVersion:    acp.ProtocolVersionNumber,
			ClientInfo:         &client,
			ClientCapabilities: o.Capabilities,
		})
	})
	if err != nil {
		c.fail(err)
		return nil, fmt.Errorf("acpclient: initialize: %w", err)
	}
	if resp.ProtocolVersion != acp.ProtocolVersionNumber {
		c.fail(fmt.Errorf("acpclient: the agent speaks ACP version %d, not %d", resp.ProtocolVersion, acp.ProtocolVersionNumber))
		return nil, c.Err()
	}
	c.agent = resp
	c.steering = offersSteering(resp.Meta)
	return c, nil
}

// Agent is the agent's name, version and capabilities, as the agent stated them.
func (c *Conn) Agent() acp.InitializeResponse { return c.agent }

// Steers reports whether the agent offers steering, without which Steer fails with ErrNoSteering.
func (c *Conn) Steers() bool { return c.steering }

// Forks reports whether the agent offers session/fork.
func (c *Conn) Forks() bool { return c.agent.AgentCapabilities.SessionCapabilities.Fork != nil }

// Offers reports whether the agent names method among its extensions (legionacp.KeyExtensions).
func (c *Conn) Offers(method string) bool {
	var offered legionacp.ExtensionSet
	return c.agent.AgentCapabilities.Meta.Get(legionacp.KeyExtensions, &offered) == nil && slices.Contains(offered.Methods, method)
}

// Done closes when the connection ends. What the agent wrote before still comes, until its output ends
// or the caller calls Close.
func (c *Conn) Done() <-chan struct{} { return c.ended }

// Drained closes when the agent's output has ended and the handler has had each notification of it.
func (c *Conn) Drained() <-chan struct{} { return c.drained }

// Err is why the connection ended, and nil while it stands.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection. The handler can still get the updates the queue holds after Close
// returns, and after Done closes, because no update is dropped. A caller that frees what its
// handler touches frees it from the handler, never from the goroutine that closed the connection.
func (c *Conn) Close() error {
	c.end(errClosedByCaller)
	return c.rw.Close()
}

// CancelTurn stops one turn of a session that Attach joined. The agent does nothing where another turn
// runs, and gives no answer: the end of the turn shows the stop.
func (c *Conn) CancelTurn(ctx context.Context, sessionID, turn string) error {
	meta, err := metaOf(map[string]any{legionacp.KeyTurn: turn})
	if err != nil {
		return err
	}
	return c.tell(ctx, func(ctx context.Context) error {
		return c.csc.Cancel(ctx, acp.CancelNotification{SessionId: acp.SessionId(sessionID), Meta: meta})
	})
}

// SetOption sets one configuration option, such as the model, of a session that Attach joined.
func (c *Conn) SetOption(ctx context.Context, sessionID string, id acp.SessionConfigId, value string) error {
	_, err := request(ctx, c, func(ctx context.Context) (acp.SetSessionConfigOptionResponse, error) {
		return c.csc.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
			ValueId: &acp.SetSessionConfigOptionValueId{
				SessionId: acp.SessionId(sessionID),
				ConfigId:  id,
				Value:     acp.SessionConfigValueId(value),
			},
		})
	})
	return err
}

// Authenticate is called after Connect and before a session is used, where the agent asks for it.
func (c *Conn) Authenticate(ctx context.Context, r acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return request(ctx, c, func(ctx context.Context) (acp.AuthenticateResponse, error) { return c.csc.Authenticate(ctx, r) })
}

// ListSessions gives the sessions that the agent has saved.
func (c *Conn) ListSessions(ctx context.Context, r acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return request(ctx, c, func(ctx context.Context) (acp.ListSessionsResponse, error) { return c.csc.ListSessions(ctx, r) })
}

// Call sends an extension method on this same connection and returns the agent's answer.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return request(ctx, c, func(ctx context.Context) (json.RawMessage, error) { return c.csc.CallExtension(ctx, method, params) })
}

// Attach joins a session that another client opened, on this same connection. What the session says
// after that reaches the handler.
func (c *Conn) Attach(ctx context.Context, p legionacp.AttachParams) (legionacp.AttachResult, error) {
	var joined legionacp.AttachResult
	answer, err := c.Call(ctx, attachCall, p)
	if err != nil {
		return joined, err
	}
	if err := json.Unmarshal(answer, &joined); err != nil {
		return joined, fmt.Errorf("acpclient: the answer to %s does not decode: %w", legionacp.MethodAttach, err)
	}
	return joined, nil
}

// Notify sends an extension notification on this same connection.
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	return c.tell(ctx, func(ctx context.Context) error { return c.csc.NotifyExtension(ctx, method, params) })
}

// tell is request for what has no answer: it returns once the notification is written.
func (c *Conn) tell(ctx context.Context, send func(context.Context) error) error {
	_, err := request(ctx, c, func(ctx context.Context) (struct{}, error) { return struct{}{}, send(ctx) })
	return err
}

// SessionUpdate refuses a session/update that the agent sent as a request. ACP states it as a
// notification, and split takes each of those before the SDK sees it.
func (c *Conn) SessionUpdate(context.Context, acp.SessionNotification) error {
	return acp.NewInvalidRequest(map[string]string{"error": "session/update is a notification"})
}

// RequestPermission asks the handler, because no person is present.
func (c *Conn) RequestPermission(ctx context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return c.h.Permission(ctx, p)
}

// HandleExtensionMethod gives the handler every request whose method starts with "_". split takes
// the notifications before the SDK sees them.
func (c *Conn) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	result, reqErr := c.h.Extension(ctx, method, params)
	if reqErr != nil {
		return nil, reqErr
	}
	return result, nil
}

// CompleteElicitation is a notification, and this package answers no elicitation.
func (c *Conn) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

// The client methods this package does not serve. Handler has no method for any of them, so the
// agent is told so rather than left waiting.
func (c *Conn) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
}

func (c *Conn) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (c *Conn) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (c *Conn) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (c *Conn) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (c *Conn) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (c *Conn) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (c *Conn) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}

// split reads the agent's lines, takes each session/update notification into the queue, and gives
// the SDK the rest. An update therefore never passes through the SDK's notification queue, so a
// slow handler holds back no answer, and no union decoder can lose an update. An update that came
// before an answer is in the queue before the SDK gets that answer, which settle rests on. An
// extension notification takes the same way, so that it keeps its place among the updates. split
// is the only sender on the queue, and closes it when it ends.
func (c *Conn) split(r io.Reader, w *io.PipeWriter) {
	defer close(c.queue)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, readBufferSize), maxReadLine)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if next, ok := c.queued(line); ok {
			c.take(next)
			continue
		}
		_, _ = w.Write(append(line, '\n'))
	}

	// The cause is kept before the pipe ends, because the SDK's end reads it.
	err := scanner.Err()
	c.setErr(readCause(err))
	_ = w.CloseWithError(err)
}

// queued is the notification in one line of the agent, where the line is one that the queue takes:
// a session/update, or a notification whose method starts with "_". It keeps its own copy of the
// bytes, because the reader uses line's again.
func (c *Conn) queued(line []byte) (notification, bool) {
	var envelope struct {
		ID     *json.RawMessage `json:"id"`
		Method string           `json:"method"`
		Params json.RawMessage  `json:"params"` // Decoding copies it out of line.
	}
	if json.Unmarshal(line, &envelope) != nil || envelope.ID != nil {
		return notification{}, false
	}
	switch {
	case envelope.Method == acp.ClientMethodSessionUpdate:
		update := c.read(envelope.Params)
		return notification{update: &update}, true
	case strings.HasPrefix(envelope.Method, "_"):
		return notification{method: envelope.Method, params: envelope.Params}, true
	}
	return notification{}, false
}

// read makes an Update of a session/update's params. Nothing it cannot decode is dropped: the
// handler gets the agent's own bytes with the fault that says what could not be read.
func (c *Conn) read(params json.RawMessage) Update {
	update := Update{Raw: params}

	var head struct {
		SessionID acp.SessionId `json:"sessionId"`
		Update    struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	if err := json.Unmarshal(update.Raw, &head); err != nil {
		update.Fault, update.Err = FaultEnvelope, err
	} else {
		update.SessionID = head.SessionID
		update.Kind = head.Update.Kind

		var typed acp.SessionNotification
		err := json.Unmarshal(update.Raw, &typed)
		switch {
		case update.SessionID == "" || update.Kind == "":
			update.Fault, update.Err = FaultEnvelope, errors.Join(errNoHead, err)
		case err == nil:
			update.Typed = &typed
		case listsKind(update.Kind):
			update.Fault, update.Err = FaultContent, err
		default:
			update.Fault, update.Err = FaultKind, err
		}
	}
	if update.Fault != FaultNone {
		// A kind the SDK does not list is ordinary traffic for some agents; the others are faults.
		level := slog.LevelWarn
		if update.Fault == FaultKind {
			level = slog.LevelDebug
		}
		c.log.Log(context.Background(), level, "acpclient: an update this SDK cannot decode",
			"fault", update.Fault.String(), "kind", update.Kind, "session", string(update.SessionID), "err", update.Err)
	}
	return update
}

// take puts one notification into the queue once it has room, also after the end, because no update
// is dropped.
func (c *Conn) take(n notification) {
	c.queue <- n
	c.mu.Lock()
	c.arrived++
	c.mu.Unlock()
}

// errNoHead is behind a FaultEnvelope whose params are an object without what every update states.
var errNoHead = errors.New("acpclient: a session/update with no sessionId or no sessionUpdate")

// listsKind asks this SDK whether it lists kind, by giving its union an update that holds the
// discriminator and nothing else. The answer is the SDK's own, never a list kept here, so a kind
// that a later SDK adds needs no edit. A listed kind whose content the SDK refuses still answers
// true, which is what tells FaultContent from FaultKind.
func listsKind(kind string) bool {
	probe, err := json.Marshal(map[string]string{"sessionUpdate": kind})
	if err != nil {
		return false
	}
	var update acp.SessionUpdate
	return json.Unmarshal(probe, &update) == nil
}

// deliver gives the handler each notification, in the order in which the agent sent them, until
// split has closed the queue and the handler has had what it held.
func (c *Conn) deliver() {
	defer close(c.drained)
	for n := range c.queue {
		if n.update != nil {
			c.h.Update(*n.update)
		} else if _, err := c.h.Extension(context.Background(), n.method, n.params); err != nil && err.Code != codeMethodNotFound {
			c.log.Warn("acpclient: the handler refused a notification", "method", n.method, "err", err)
		}
		c.mu.Lock()
		c.delivered++
		c.cond.Broadcast()
		c.mu.Unlock()
	}
}

// settle returns once the handler has had every notification that came before the answer the
// caller just got, or ctx ends. It can also cover a few that came after it.
func (c *Conn) settle(ctx context.Context) error {
	return c.waitDelivered(ctx, c.arrivedCount())
}

// waitDelivered returns once the handler has had the first target notifications, or ctx ends.
func (c *Conn) waitDelivered(ctx context.Context, target uint64) error {
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
		case <-stop:
			return
		}
		c.mu.Lock()
		c.cond.Broadcast()
		c.mu.Unlock()
	}()

	c.mu.Lock()
	defer c.mu.Unlock()
	for c.delivered < target {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.cond.Wait()
	}
	return nil
}

// arrivedCount is how many notifications the queue has taken.
func (c *Conn) arrivedCount() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.arrived
}

// fail ends the connection with err as its cause.
func (c *Conn) fail(err error) {
	c.end(err)
	_ = c.rw.Close()
}

// setErr keeps the first cause.
func (c *Conn) setErr(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.cond.Broadcast()
	c.mu.Unlock()
}

// end closes Done, once, with cause where nothing else named one.
func (c *Conn) end(cause error) {
	c.endOnce.Do(func() {
		if cause == nil {
			cause = errConnEnded
		}
		c.setErr(cause)
		close(c.ended)
	})
}

// errClosedByCaller is Err's answer after Close.
var errClosedByCaller = errors.New("acpclient: the caller closed the connection")

// attachCall stands for session/attach until the bytes leave. ACP has that method in a draft only, and
// the SDK sends no method that it does not list and that does not begin with "_".
const attachCall = "_" + legionacp.MethodAttach

// agentInput is what the SDK writes to, one whole message in each call. A failed write ends the
// connection with its own cause.
type agentInput struct {
	c       *Conn
	cursors bool
}

func (w agentInput) Write(p []byte) (int, error) {
	line := bytes.Replace(p, []byte(`"method":"`+attachCall+`"`), []byte(`"method":"`+legionacp.MethodAttach+`"`), 1)
	if w.cursors {
		line = askForCursors(line)
	}
	if _, err := w.c.rw.Write(line); err != nil {
		w.c.end(fmt.Errorf("acpclient: writing to the agent: %w", err))
		return 0, err
	}
	return len(p), nil
}

func askForCursors(line []byte) []byte {
	if !bytes.Contains(line, []byte(`"method":"`+acp.AgentMethodInitialize+`"`)) {
		return line
	}
	var message map[string]any
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	if decoder.Decode(&message) != nil || message["method"] != acp.AgentMethodInitialize {
		return line
	}
	params, _ := message["params"].(map[string]any)
	capabilities, _ := params["clientCapabilities"].(map[string]any)
	session, _ := capabilities["session"].(map[string]any)
	if capabilities == nil {
		return line
	}
	if session == nil {
		session = make(map[string]any)
	}
	session["cursors"], capabilities["session"] = struct{}{}, session
	asking, err := json.Marshal(message)
	if err != nil {
		return line
	}
	return append(asking, '\n')
}

// readCause is why the agent's output ended, and nil for an ordinary end of input, which Close and
// the agent's own exit both give.
func readCause(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	return fmt.Errorf("acpclient: reading the agent: %w", err)
}

// offersSteering reads the agent's steering capability out of initialize's top-level _meta, which
// is where the steering convention states it, beside agentCapabilities rather than in it:
// claude-agent-acp v0.120.1 (src/v1/steering.ts, src/v1/acp-agent.ts), codex-acp v2.18.0
// (src/CodexAcpServer.ts) and Legion's own harness (legionacp.SteeringSupported) all state it
// there. legionacp spells the convention's names, so this package does not spell them again.
func offersSteering(meta acp.Meta) bool {
	raw, ok := meta[legionacp.SteeringKey]
	if !ok {
		return false
	}
	var value legionacp.SteeringSupported
	return json.Unmarshal(raw, &value) == nil && value.Supported
}

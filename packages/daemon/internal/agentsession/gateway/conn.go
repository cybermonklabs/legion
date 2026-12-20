package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// conn is the ACP agent of one client connection: the sessions it created or loaded, each with
// the stream that carries the session's events to the client.
type conn struct {
	g *Gateway
	// side is the connection's client side; ready closes once it is set.
	side  *acp.AgentSideConnection
	ready chan struct{}
	// ctx ends when the connection does. A prompt waits for its turn on it rather than on its own
	// request's context, which session/cancel ends before the turn has ended.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	streams map[uuid.UUID]*stream
	// mine holds the delivery ids of the prompts this connection sent, oldest first: the client
	// shows those itself, so its streams do not send them back.
	mine []string
	// legion says the client opted in to the Legion notification at initialize.
	legion bool
}

var (
	_ acp.Agent                  = (*conn)(nil)
	_ acp.AgentLoader            = (*conn)(nil)
	_ acp.ExtensionMethodHandler = (*conn)(nil)
)

func newConn(ctx context.Context, g *Gateway) *conn {
	ctx, cancel := context.WithCancel(ctx)
	return &conn{g: g, ready: make(chan struct{}), ctx: ctx, cancel: cancel, streams: map[uuid.UUID]*stream{}}
}

// client is the connection's client side, once ServeStdio has made it.
func (c *conn) client() *acp.AgentSideConnection {
	<-c.ready
	return c.side
}

// ownDeliveries is how many of its own delivery ids a connection remembers.
const ownDeliveries = 256

func (c *conn) own(deliveryID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.mine, deliveryID) {
		return
	}
	if len(c.mine) == ownDeliveries {
		c.mine = c.mine[1:]
	}
	c.mine = append(c.mine, deliveryID)
}

func (c *conn) isMine(deliveryID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.mine, deliveryID)
}

func (c *conn) close() {
	c.cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.streams {
		c.g.detach(s)
	}
	c.streams = map[uuid.UUID]*stream{}
}

// stream is the connection's stream of sid, started at seq next if it has none yet.
func (c *conn) stream(sid uuid.UUID, next int64) *stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.streams[sid]; ok {
		return s
	}
	s := newStream(c, sid, next)
	c.streams[sid] = s
	c.g.attach(s)
	go s.pump()
	return s
}

// Initialize states loadSession, the prompt content this agent takes, the Legion extensions
// under agentCapabilities._meta[Namespace] and, as the steering convention puts it, steering
// under the answer's own _meta. A client that names Namespace in its capabilities' _meta gets
// MethodTurnEnded; to others, which may answer an unknown notification with an error, none is
// sent.
func (c *conn) Initialize(_ context.Context, params acp.InitializeRequest) (acp.InitializeResponse, error) {
	_, optedIn := params.ClientCapabilities.Meta[Namespace]
	c.mu.Lock()
	c.legion = optedIn
	c.mu.Unlock()
	caps := acp.AgentCapabilities{
		LoadSession:        true,
		PromptCapabilities: acp.PromptCapabilities{Image: true, EmbeddedContext: true},
	}
	if err := caps.Meta.Set(Namespace, Extensions()); err != nil {
		return acp.InitializeResponse{}, err
	}
	resp := acp.InitializeResponse{
		ProtocolVersion:   acp.ProtocolVersionNumber,
		AgentCapabilities: caps,
		AgentInfo:         &acp.Implementation{Name: "legion", Title: acp.Ptr("Legion harness"), Version: c.g.opts.Version},
		AuthMethods:       []acp.AuthMethod{},
	}
	if err := resp.Meta.Set("steering", map[string]bool{"supported": true}); err != nil {
		return acp.InitializeResponse{}, err
	}
	return resp, nil
}

func (c *conn) optedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.legion
}

func (c *conn) NewSession(ctx context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	if len(params.McpServers) > 0 {
		return acp.NewSessionResponse{}, acp.NewInvalidParams(map[string]string{"error": "this harness takes no MCP servers from the client yet"})
	}
	var meta NewSessionMeta
	if err := getMeta(params.Meta, &meta); err != nil {
		return acp.NewSessionResponse{}, err
	}
	spec := sessionlog.SessionSpec{Agent: meta.Agent, Tools: meta.Tools}
	if spec.Agent == "" {
		spec.Agent = c.g.opts.Agent
	}
	if params.Cwd != "" {
		spec.Workspace = &sessionlog.WorkspaceRef{Executor: c.g.opts.Executor, Path: params.Cwd}
	}
	sid, err := c.g.log.Create(ctx, spec)
	if err != nil {
		return acp.NewSessionResponse{}, fmt.Errorf("create the session: %w", err)
	}
	c.stream(sid, 1)
	return acp.NewSessionResponse{SessionId: acp.SessionId(sid.String())}, nil
}

// LoadSession replays the session to the client from its newest checkpoint, never its whole
// log: the checkpoint's window items, which stand for everything it covers, then each event
// after them. With _meta.legion.afterSeq at or past what the checkpoint covers, it replays only
// the events after that seq, for a client that saw the rest.
func (c *conn) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	var meta LoadSessionMeta
	if err := getMeta(params.Meta, &meta); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	replay := replayPlan(snap, meta.AfterSeq)
	r := c.newReplay(sid)
	if replay.checkpoint != nil {
		if err := r.checkpoint(ctx, *replay.checkpoint); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	for _, ev := range replay.events {
		if err := r.event(ctx, ev); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	c.stream(sid, snap.Head.HeadSeq+1)
	resp := acp.LoadSessionResponse{}
	if err := setMeta(&resp.Meta, LoadSessionResult{HeadSeq: snap.Head.HeadSeq, FromCheckpoint: replay.checkpoint != nil}); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	return resp, nil
}

// replay is what session/load sends: a checkpoint to open with, or none, then events.
type replay struct {
	checkpoint *event.Event
	events     []event.Event
}

func replayPlan(snap sessionlog.Snapshot, afterSeq *int64) replay {
	covers := int64(0)
	if snap.Checkpoint != nil {
		if cp, err := event.Decode[event.Checkpoint](snap.Checkpoint.Body); err == nil {
			covers = cp.CoversToSeq
		}
	}
	if afterSeq != nil && *afterSeq >= covers {
		var evs []event.Event
		for _, ev := range snap.Tail {
			if ev.Seq > *afterSeq && ev.Kind != event.KindCheckpoint {
				evs = append(evs, ev)
			}
		}
		return replay{events: evs}
	}
	var evs []event.Event
	for _, ev := range snap.Tail {
		if ev.Kind != event.KindCheckpoint {
			evs = append(evs, ev)
		}
	}
	return replay{checkpoint: snap.Checkpoint, events: evs}
}

// promptStream is the stream a prompt of input seq waits on: the connection's stream of sid, or,
// where it has none, a new one from seq, so the pump sees every event after the input. A repeat
// of an input that may be old starts the new stream at the head instead, and waitTurn reads the
// events between the input and the head itself.
func (c *conn) promptStream(sid uuid.UUID, seq int64, dup bool) (*stream, error) {
	c.mu.Lock()
	s, ok := c.streams[sid]
	c.mu.Unlock()
	if ok {
		return s, nil
	}
	start := seq
	if dup {
		snap, err := c.g.log.Load(c.ctx, sid)
		if err != nil {
			return nil, logError(sid, err)
		}
		start = snap.Head.HeadSeq + 1
	}
	return c.stream(sid, start), nil
}

// Prompt commits the prompt as an input and answers when the turn that took it ends. The input
// is committed before anything else happens to it: a repeat of its delivery id appends nothing
// and waits for the same turn. The SDK ends this request's context on a session/cancel and when a
// newer prompt of the session arrives, but neither ends the turn, and no input is dropped: the
// prompt commits and waits on the connection's context, and a cancelled turn ends it cancelled.
// A prompt always wakes its session, so no prompt waits on a quiet input: a quiet input goes
// through MethodSubmit, which answers at once.
func (c *conn) Prompt(_ context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	var meta PromptMeta
	if err := getMeta(params.Meta, &meta); err != nil {
		return acp.PromptResponse{}, err
	}
	if meta.Wake != nil && !*meta.Wake {
		return acp.PromptResponse{}, acp.NewInvalidParams(map[string]string{"error": "session/prompt always wakes its session; send a quiet input with " + MethodSubmit})
	}
	in, err := promptInput(params.Prompt, meta.DeliveryID, nil, meta.Source)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	c.own(in.DeliveryID)
	seq, dup, err := c.appendInput(c.ctx, sid, in)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	s, err := c.promptStream(sid, seq, dup)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	end, err := s.waitTurn(c.ctx, seq)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if end.ended {
		return acp.PromptResponse{}, endedError(sid, fmt.Sprintf("the session ended at seq %d before a turn took input %d", end.seq, seq))
	}
	resp := acp.PromptResponse{StopReason: stopReason(end.body.Code), Usage: usage(end.body.Usage)}
	note := turnEndedNote(sid, end.seq, end.body)
	note.InputSeq = seq
	if err := setMeta(&resp.Meta, note); err != nil {
		return acp.PromptResponse{}, err
	}
	return resp, nil
}

// appendInput commits in to sid's log as a gateway input, unless the session has ended: an ended
// session starts no turn, so its prompt would wait for none.
func (c *conn) appendInput(ctx context.Context, sid uuid.UUID, in event.Input) (int64, bool, error) {
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return 0, false, logError(sid, err)
	}
	if snap.Head.State == sessionlog.StateEnded {
		return 0, false, endedError(sid, "the session has ended and takes no input")
	}
	ev, err := event.New(event.KindInput, event.AuthorGateway, in)
	if err != nil {
		return 0, false, err
	}
	seq, dup, err := c.g.log.AppendInput(ctx, sid, ev)
	if err != nil {
		return 0, false, logError(sid, err)
	}
	return seq, dup, nil
}

// endedError refuses a request on an ended session, naming the session and its state.
func endedError(sid uuid.UUID, why string) error {
	return acp.NewRequestError(-32600, "Invalid request", map[string]string{"sessionId": sid.String(), "state": string(sessionlog.StateEnded), "error": why})
}

// Cancel appends a cancel request, which the session's driver applies to the turn running when
// it reads it.
func (c *conn) Cancel(ctx context.Context, params acp.CancelNotification) error {
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return err
	}
	ev, err := event.New(event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{})
	if err != nil {
		return err
	}
	if _, _, err := c.g.log.AppendInput(context.WithoutCancel(ctx), sid, ev); err != nil {
		return logError(sid, err)
	}
	return nil
}

func (c *conn) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, acp.NewMethodNotFound(acp.AgentMethodAuthenticate)
}

func (c *conn) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, acp.NewMethodNotFound(acp.AgentMethodLogout)
}

func (c *conn) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionClose)
}

func (c *conn) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionDelete)
}

func (c *conn) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionList)
}

func (c *conn) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionResume)
}

func (c *conn) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return acp.SetSessionConfigOptionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionSetConfigOption)
}

func (c *conn) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionSetMode)
}

// sessionID reads an ACP session id, which this gateway gives out as the log's session UUID.
func sessionID(id acp.SessionId) (uuid.UUID, error) {
	sid, err := uuid.Parse(string(id))
	if err != nil {
		return uuid.Nil, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("session id %q is no session of this harness", id)})
	}
	return sid, nil
}

// errResourceNotFound is ACP's code for a session or other resource the agent does not hold.
const errResourceNotFound = -32002

// logError is err of the log as the client should read it.
func logError(sid uuid.UUID, err error) error {
	if errors.Is(err, sessionlog.ErrNoSession) {
		return acp.NewRequestError(errResourceNotFound, "Resource not found", map[string]string{"sessionId": sid.String()})
	}
	return err
}

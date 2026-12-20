package gateway

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// conn is the ACP agent of one client connection: the sessions it streams, each with the stream
// that carries the session's events to the client.
type conn struct {
	g *Gateway
	// id names the connection in the delivery id a request that names none gets (deliveryReader).
	id uuid.UUID
	// token is the listener's token a client authenticates with; nil on stdio, which needs none.
	token []byte
	// side is the connection's client side; ready closes once it is set.
	side  *acp.AgentSideConnection
	ready chan struct{}
	// ctx ends when the connection does. A prompt waits for its turn on it rather than on its own
	// request's context, which session/cancel ends before the turn has ended.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	streams map[uuid.UUID]*stream
	// mine holds the delivery ids of the inputs this connection sent, oldest first: the client
	// shows those itself, so its streams do not send them back.
	mine []string
	// legion says the client opted in to the Legion notification at initialize; authed, that it
	// authenticated with the listener's token.
	legion bool
	authed bool
}

var (
	_ acp.Agent                  = (*conn)(nil)
	_ acp.AgentLoader            = (*conn)(nil)
	_ acp.ExtensionMethodHandler = (*conn)(nil)
)

func newConn(ctx context.Context, g *Gateway, token []byte) *conn {
	ctx, cancel := context.WithCancel(ctx)
	return &conn{g: g, id: uuid.New(), token: token, ready: make(chan struct{}), ctx: ctx, cancel: cancel, streams: map[uuid.UUID]*stream{}}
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

func (c *conn) optedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.legion
}

// authorize refuses every request of a listener's connection whose client has not authenticated
// with the listener's token. Any such client may act on every session: Slice B narrows it.
func (c *conn) authorize() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != nil && !c.authed {
		return acp.NewAuthRequired(map[string]string{"methodId": legionacp.AuthMethodToken})
	}
	return nil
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

// Initialize states loadSession, session/close, the prompt content this agent takes, the Legion
// extensions and how session/load replays in agentCapabilities._meta, the token method on a
// listener's connection, and, as the steering convention puts it, steering in the answer's own
// _meta. A client whose capabilities' _meta holds legionacp.KeyExtensions gets
// legionacp.MethodTurnEnded; to others, which may answer an unknown notification with an error,
// none is sent.
func (c *conn) Initialize(_ context.Context, params acp.InitializeRequest) (acp.InitializeResponse, error) {
	_, optedIn := params.ClientCapabilities.Meta[legionacp.KeyExtensions]
	c.mu.Lock()
	c.legion = optedIn
	c.mu.Unlock()
	caps := acp.AgentCapabilities{
		LoadSession:         true,
		PromptCapabilities:  acp.PromptCapabilities{Image: true, EmbeddedContext: true},
		SessionCapabilities: acp.SessionCapabilities{Close: &acp.SessionCloseCapabilities{}},
	}
	if err := caps.Meta.Set(legionacp.KeyExtensions, legionacp.Extensions()); err != nil {
		return acp.InitializeResponse{}, err
	}
	if err := caps.Meta.Set(legionacp.KeyReplay, legionacp.ReplayFromCheckpoint); err != nil {
		return acp.InitializeResponse{}, err
	}
	resp := acp.InitializeResponse{
		ProtocolVersion:   acp.ProtocolVersionNumber,
		AgentCapabilities: caps,
		AgentInfo:         &acp.Implementation{Name: "legion", Title: acp.Ptr("Legion harness"), Version: c.g.opts.Version},
		AuthMethods:       []acp.AuthMethod{},
	}
	if c.token != nil {
		resp.AuthMethods = []acp.AuthMethod{{Agent: &acp.AuthMethodAgent{Id: legionacp.AuthMethodToken, Name: legionacp.AuthMethodTokenName}}}
	}
	if err := resp.Meta.Set(legionacp.SteeringKey, legionacp.SteeringSupported{Supported: true}); err != nil {
		return acp.InitializeResponse{}, err
	}
	return resp, nil
}

// Authenticate takes the listener's token, compared in constant time.
func (c *conn) Authenticate(_ context.Context, params acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	if c.token == nil || params.MethodId != legionacp.AuthMethodToken {
		return acp.AuthenticateResponse{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("this connection offers no authentication method %q", params.MethodId)})
	}
	var token string
	if err := metaValue(params.Meta, legionacp.KeyToken, &token); err != nil {
		return acp.AuthenticateResponse{}, err
	}
	if subtle.ConstantTimeCompare([]byte(token), c.token) != 1 {
		return acp.AuthenticateResponse{}, acp.NewAuthRequired(map[string]string{"error": "the token is not the listener's"})
	}
	c.mu.Lock()
	c.authed = true
	c.mu.Unlock()
	return acp.AuthenticateResponse{}, nil
}

// NewSession creates a session from its Legion _meta: an agent definition by name
// (legionacp.KeyAgent) or by its text (legionacp.KeyAgentDefinition, stored by digest), never
// both; a workspace (legionacp.KeyWorkspace, else the cwd on the gateway's executor); the tools;
// and a delivery id, the session's key, under which a repeated session/new answers the first
// session.
func (c *conn) NewSession(ctx context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	if err := c.authorize(); err != nil {
		return acp.NewSessionResponse{}, err
	}
	if len(params.McpServers) > 0 {
		return acp.NewSessionResponse{}, acp.NewInvalidParams(map[string]string{"error": "this harness takes no MCP servers from the client yet"})
	}
	var (
		spec       sessionlog.SessionSpec
		definition *legionacp.AgentDefinition
		workspace  *legionacp.WorkspaceRef
	)
	for key, v := range map[string]any{legionacp.KeyAgent: &spec.Agent, legionacp.KeyAgentDefinition: &definition, legionacp.KeyWorkspace: &workspace, legionacp.KeyTools: &spec.Tools, legionacp.KeyDeliveryID: &spec.Key} {
		if err := metaValue(params.Meta, key, v); err != nil {
			return acp.NewSessionResponse{}, err
		}
	}
	switch {
	case spec.Agent != "" && definition != nil:
		return acp.NewSessionResponse{}, acp.NewInvalidParams(map[string]string{"error": fmt.Sprintf("session/new names both %s and %s; name an agent definition or carry one, not both", legionacp.KeyAgent, legionacp.KeyAgentDefinition)})
	case definition != nil:
		if definition.Name == "" || definition.Body == "" {
			return acp.NewSessionResponse{}, acp.NewInvalidParams(map[string]string{"error": legionacp.KeyAgentDefinition + " needs a name and a body"})
		}
		digest, err := c.g.log.PutAgentDefinition(ctx, definition.Name, []byte(definition.Body))
		if err != nil {
			return acp.NewSessionResponse{}, fmt.Errorf("store the agent definition: %w", err)
		}
		spec.Agent, spec.AgentDigest = definition.Name, digest
	case spec.Agent == "":
		spec.Agent = c.g.opts.Agent
	}
	switch {
	case workspace != nil:
		spec.Workspace = &event.WorkspaceRef{ExecutorID: workspace.ExecutorID, Dir: workspace.Dir}
	case params.Cwd != "":
		spec.Workspace = &event.WorkspaceRef{ExecutorID: c.g.opts.Executor, Dir: params.Cwd}
	}
	sid, err := c.g.log.Create(ctx, spec)
	if err != nil {
		return acp.NewSessionResponse{}, fmt.Errorf("create the session: %w", err)
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	c.stream(sid, snap.Head.HeadSeq+1)
	return acp.NewSessionResponse{SessionId: acp.SessionId(sid.String())}, nil
}

// LoadSession replays the session to the client from its newest checkpoint, never its whole
// log: the checkpoint's window items, which stand for everything it covers, then each event
// after them. With legionacp.KeyAfterSeq at or past what the checkpoint covers, it replays only
// the events after that seq, for a client that saw the rest.
func (c *conn) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	if err := c.authorize(); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	var afterSeq *int64
	if err := metaValue(params.Meta, legionacp.KeyAfterSeq, &afterSeq); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	replay := replayPlan(snap, afterSeq)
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
	if err := resp.Meta.Set(legionacp.KeyLoad, legionacp.LoadResult{HeadSeq: snap.Head.HeadSeq, FromCheckpoint: replay.checkpoint != nil}); err != nil {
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
// through legionacp.MethodSubmit, which answers at once. A prompt that names no delivery id has
// one from deliveryReader, so the client's retry of one JSON-RPC request is one input.
func (c *conn) Prompt(_ context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	if err := c.authorize(); err != nil {
		return acp.PromptResponse{}, err
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	meta, err := readPromptMeta(params.Meta)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if meta.wake != nil && !*meta.wake {
		return acp.PromptResponse{}, acp.NewInvalidParams(map[string]string{"error": "session/prompt always wakes its session; send a quiet input with " + legionacp.MethodSubmit})
	}
	in, err := promptInput(params.Prompt, meta.deliveryID, nil, meta.source)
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
	if err := resp.Meta.Set(legionacp.KeyTurnEnded, note); err != nil {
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
	return c.appendRequest(ctx, sid, event.KindInput, in)
}

// appendRequest commits a gateway input of kind with body to sid's log. Each body names its
// delivery id: the log keeps one entry per delivery id and answers a repeat with its seq.
func (c *conn) appendRequest(ctx context.Context, sid uuid.UUID, kind event.Kind, body any) (int64, bool, error) {
	ev, err := event.New(kind, event.AuthorGateway, body)
	if err != nil {
		return 0, false, err
	}
	seq, dup, err := c.g.log.AppendInput(ctx, sid, ev, sessionlog.AppendOpts{})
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
// it reads it. session/cancel is a notification, with no JSON-RPC id to derive a delivery id from,
// so each gets a new one.
func (c *conn) Cancel(ctx context.Context, params acp.CancelNotification) error {
	if err := c.authorize(); err != nil {
		return err
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return err
	}
	body := struct {
		DeliveryID string `json:"delivery_id"`
	}{DeliveryID: "acp:" + c.id.String() + ":cancel:" + uuid.NewString()}
	_, _, err = c.appendRequest(context.WithoutCancel(ctx), sid, event.KindCancelRequested, body)
	return err
}

// CloseSession asks the session's driver to end it, as legionacp.MethodClose does.
func (c *conn) CloseSession(ctx context.Context, params acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	var deliveryID string
	if err := metaValue(params.Meta, legionacp.KeyDeliveryID, &deliveryID); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	_, err := c.closeSession(ctx, legionacp.CloseParams{SessionID: string(params.SessionId), Reason: acp.AgentMethodSessionClose, DeliveryID: deliveryID})
	return acp.CloseSessionResponse{}, err
}

func (c *conn) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, acp.NewMethodNotFound(acp.AgentMethodLogout)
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

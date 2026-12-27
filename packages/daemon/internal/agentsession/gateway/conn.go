package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"slices"
	"sync"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type conn struct {
	g         *Gateway
	id        uuid.UUID
	callers   []tokenCaller
	side      *acp.AgentSideConnection
	ready     chan struct{}
	ctx       context.Context
	cancel    context.CancelCauseFunc
	liveBytes atomic.Int64

	mu          sync.Mutex
	streams     map[uuid.UUID]*stream
	ended       map[uuid.UUID]bool
	mine        []string
	actor       event.Actor
	toolUser    string
	legion      bool
	arrivals    int64
	uncommitted map[string]map[int64]*pendingPrompt
	unanswered  map[string]map[int64]*pendingPrompt
	promptIDs   map[string]promptRef
	stops       map[string]map[int64]chan struct{}
	stopIDs     map[string]promptRef
	marks       map[int64]receiptMark
	markIDs     map[string]int64
}

var (
	_ acp.Agent                  = (*conn)(nil)
	_ acp.AgentLoader            = (*conn)(nil)
	_ acp.ExtensionMethodHandler = (*conn)(nil)
)

func newConn(ctx context.Context, g *Gateway, callers []tokenCaller, actor event.Actor) *conn {
	ctx, cancel := context.WithCancelCause(ctx)
	return &conn{
		g: g, id: uuid.New(), callers: callers, actor: actor, ready: make(chan struct{}), ctx: ctx, cancel: cancel,
		streams: map[uuid.UUID]*stream{}, ended: map[uuid.UUID]bool{},
		uncommitted: map[string]map[int64]*pendingPrompt{}, unanswered: map[string]map[int64]*pendingPrompt{},
		promptIDs: map[string]promptRef{}, stops: map[string]map[int64]chan struct{}{}, stopIDs: map[string]promptRef{},
		marks: map[int64]receiptMark{}, markIDs: map[string]int64{},
	}
}

func (c *conn) client() *acp.AgentSideConnection {
	<-c.ready
	return c.side
}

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

func (c *conn) actorOf(meta acp.Meta) (event.Actor, error) {
	c.mu.Lock()
	actor := c.actor
	c.mu.Unlock()
	if actor.Kind == "" {
		return event.Actor{}, authRequired("authenticate with " + legionacp.AuthMethodToken + " first")
	}

	if _, ok := meta[legionacp.KeyActingFor]; !ok {
		return actor, nil
	}
	var name string
	if err := metaValue(meta, legionacp.KeyActingFor, &name); err != nil {
		return actor, err
	}
	target, err := event.ParseActor(name)
	if err != nil || target.Kind == event.ActorService {
		return actor, invalidParams("%s %q must name a person or session", legionacp.KeyActingFor, name)
	}
	if actor.Kind != event.ActorService {
		return actor, sessionlog.ErrForbidden
	}
	target.Via = actor.ID
	return target, nil
}

func (c *conn) close() {
	c.cancel(nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.streams {
		c.g.detach(s)
	}
	c.streams = map[uuid.UUID]*stream{}
	clear(c.ended)
}

const liveConnectionBytes = 16 << 20

func (c *conn) reserveLive(bytes int64) bool {
	for c.ctx.Err() == nil {
		used := c.liveBytes.Load()
		if bytes > liveConnectionBytes-used {
			c.cancel(errLiveConnectionBudget)
			return false
		}
		if c.liveBytes.CompareAndSwap(used, used+bytes) {
			return true
		}
	}
	return false
}

func (c *conn) releaseLive(bytes int64) { c.liveBytes.Add(-bytes) }

func (c *conn) stream(sid uuid.UUID, next int64) *stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.streamLocked(sid, next)
}

func (c *conn) streamLocked(sid uuid.UUID, next int64) *stream {
	if s, ok := c.streams[sid]; ok {
		return s
	}
	s := newStream(c, sid, next)
	c.streams[sid] = s
	c.g.attach(s)
	go s.pump()
	return s
}

func (c *conn) waitStream(sid uuid.UUID, next int64) *stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.streamLocked(sid, next)
	s.waitRefs++
	return s
}

func (c *conn) releaseWait(s *stream) {
	c.mu.Lock()
	s.waitRefs--
	c.mu.Unlock()
}

func (c *conn) waitStreamThrough(ctx context.Context, sid uuid.UUID, seq int64) error {
	c.mu.Lock()
	s := c.streams[sid]
	if s != nil {
		s.waitRefs++
	}
	c.mu.Unlock()
	if s == nil {
		return nil
	}
	defer c.releaseWait(s)
	s.kickNow()
	return s.waitThrough(ctx, seq)
}

func (c *conn) releaseSubscription(ctx context.Context, sid uuid.UUID) error {
	c.mu.Lock()
	s := c.streams[sid]
	if s == nil || s.waitRefs != 0 {
		c.mu.Unlock()
		return nil
	}
	delete(c.streams, sid)
	c.ended[sid] = true
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.haltOnce.Do(func() { close(s.halt) })
	c.mu.Unlock()
	c.g.detach(s)
	select {
	case <-s.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *conn) Initialize(_ context.Context, params acp.InitializeRequest) (_ acp.InitializeResponse, err error) {
	defer c.asRefusal(&err)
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
	if len(c.callers) != 0 {
		resp.AuthMethods = []acp.AuthMethod{{Agent: &acp.AuthMethodAgent{Id: legionacp.AuthMethodToken, Name: legionacp.AuthMethodTokenName}}}
	}
	if err := resp.Meta.Set(legionacp.SteeringKey, legionacp.SteeringSupported{Supported: true}); err != nil {
		return acp.InitializeResponse{}, err
	}
	return resp, nil
}

func (c *conn) Authenticate(_ context.Context, params acp.AuthenticateRequest) (_ acp.AuthenticateResponse, err error) {
	defer c.asRefusal(&err)
	if len(c.callers) == 0 || params.MethodId != legionacp.AuthMethodToken {
		return acp.AuthenticateResponse{}, invalidParams("this connection offers no authentication method %q", params.MethodId)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.actor.Kind != "" {
		return acp.AuthenticateResponse{}, invalidParams("this connection is already authenticated")
	}
	var token string
	if err := metaValue(params.Meta, legionacp.KeyToken, &token); err != nil {
		return acp.AuthenticateResponse{}, err
	}
	digest := sha256.Sum256([]byte(token))
	selected := -1
	for i := range c.callers {
		match := subtle.ConstantTimeCompare(digest[:], c.callers[i].digest[:])
		selected = subtle.ConstantTimeSelect(match, i, selected)
	}
	if selected == -1 {
		return acp.AuthenticateResponse{}, authRequired("the token does not match a caller")
	}
	actor := c.callers[selected].actor
	if !directActor(actor) {
		return acp.AuthenticateResponse{}, authRequired("the token does not match an eligible caller")
	}
	c.actor = actor
	c.toolUser = c.callers[selected].toolUser
	return acp.AuthenticateResponse{}, nil
}

func (c *conn) appendRequest(ctx context.Context, sid uuid.UUID, actor event.Actor, kind event.Kind, body any, opts sessionlog.AppendOpts) (int64, bool, error) {
	ev, err := event.New(kind, event.AuthorGateway, body)
	if err != nil {
		return 0, false, err
	}
	seq, dup, err := c.g.log.AppendInput(ctx, sid, actor, ev, opts)
	if err != nil {
		return 0, false, logError(sid, err)
	}
	return seq, dup, nil
}

func (c *conn) Cancel(ctx context.Context, params acp.CancelNotification) (err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(params.Meta)
	if err == nil {
		err = c.cancelRequest(ctx, params, actor)
	} else {
		err = actorError(string(params.SessionId), actor, err)
	}
	if err != nil {
		c.g.opts.Logger.WarnContext(ctx, "session/cancel refused", "actor", actor.String(), "via", actor.Via, "sessionId", params.SessionId, "error", err)
	}
	return nil
}

func (c *conn) cancelRequest(ctx context.Context, params acp.CancelNotification, actor event.Actor) error {
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return err
	}
	c.awaitPrompts(c.ctx, string(params.SessionId), arrivalOf(params.Meta))
	body := event.CancelRequested{DeliveryID: "acp:" + c.id.String() + ":cancel:" + uuid.NewString()}
	_, _, err = c.appendRequest(context.WithoutCancel(ctx), sid, actor, event.KindCancelRequested, body, sessionlog.AppendOpts{})
	return err
}

func (c *conn) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, methodNotFound(acp.AgentMethodLogout)
}

func (c *conn) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, methodNotFound(acp.AgentMethodSessionDelete)
}

func (c *conn) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, methodNotFound(acp.AgentMethodSessionList)
}

func (c *conn) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, methodNotFound(acp.AgentMethodSessionResume)
}

func (c *conn) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return acp.SetSessionConfigOptionResponse{}, methodNotFound(acp.AgentMethodSessionSetConfigOption)
}

func (c *conn) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, methodNotFound(acp.AgentMethodSessionSetMode)
}

func sessionID(id acp.SessionId) (uuid.UUID, error) {
	sid, err := uuid.Parse(string(id))
	if err != nil {
		return uuid.Nil, invalidParams("session id %q is no session of this harness", id)
	}
	return sid, nil
}

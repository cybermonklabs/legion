package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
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
	liveBytes atomic.Int64 // live update charges across all this client's sessions

	mu      sync.Mutex
	streams map[uuid.UUID]*stream
	// ended is each session whose stream sent its end and retired: the end the stream sent was
	// the last, so a prompt that waits on the session reads the log for its answer (waitTurn)
	// rather than stream the session's events to the client again.
	ended       map[uuid.UUID]bool
	childMu     sync.Mutex
	children    map[uuid.UUID]childAssociation
	caps        projectionCaps
	mine        []string
	actor       event.Actor
	legion      bool
	airRewind   bool
	arrivals    int64
	uncommitted map[string]map[int64]*pendingPrompt
	promptIDs   map[string]promptRef
	unanswered  map[string]map[int64]struct{}
	responseIDs map[string]promptRef
	response    sync.Cond
}

type pendingPrompt struct {
	done chan struct{}
	id   string
}

type promptRef struct {
	sid     string
	arrival int64
}

var (
	_ acp.Agent                  = (*conn)(nil)
	_ acp.AgentLoader            = (*conn)(nil)
	_ acp.ExtensionMethodHandler = (*conn)(nil)
)

func newConn(ctx context.Context, g *Gateway, callers []tokenCaller, actor event.Actor) *conn {
	ctx, cancel := context.WithCancelCause(ctx)
	c := &conn{
		g: g, id: uuid.New(), callers: callers, actor: actor, ready: make(chan struct{}), ctx: ctx, cancel: cancel,
		streams: map[uuid.UUID]*stream{}, ended: map[uuid.UUID]bool{}, uncommitted: map[string]map[int64]*pendingPrompt{}, promptIDs: map[string]promptRef{},
	}
	c.response.L = &c.mu
	return c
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

func (c *conn) canRewind() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.airRewind
}

// arrivalKey is the _meta key under which deliveryReader hands a prompt or cancel its arrival on
// the connection. It never leaves the process: the reader sets it on every such line, over any
// value the client sent.
const arrivalKey = "dev.theorem.legion.gateway/arrival"

const promptCommitWait = 10 * time.Second

func (c *conn) arrive(method, sid, id string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.arrivals++
	if method == acp.AgentMethodSessionPrompt {
		if c.uncommitted[sid] == nil {
			c.uncommitted[sid] = map[int64]*pendingPrompt{}
		}
		c.uncommitted[sid][c.arrivals] = &pendingPrompt{done: make(chan struct{}), id: id}
		if id != "" {
			c.promptIDs[id] = promptRef{sid: sid, arrival: c.arrivals}
			if id[0] == '"' || id[0] == '-' || id[0] >= '0' && id[0] <= '9' {
				if c.unanswered == nil {
					c.unanswered = make(map[string]map[int64]struct{})
					c.responseIDs = make(map[string]promptRef)
				}
				if c.unanswered[sid] == nil {
					c.unanswered[sid] = make(map[int64]struct{})
				}
				c.unanswered[sid][c.arrivals] = struct{}{}
				c.responseIDs[id] = promptRef{sid: sid, arrival: c.arrivals}
			}
		}
	}
	return c.arrivals
}

func (c *conn) committed(sid string, arrival int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked(sid, arrival)
}

func (c *conn) responded(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ref, ok := c.promptIDs[id]; ok {
		c.clearLocked(ref.sid, ref.arrival)
	}
}

func (c *conn) tracksResponses() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.promptIDs) != 0 || len(c.responseIDs) != 0
}

func (c *conn) responseWritten(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ref, ok := c.responseIDs[id]
	if !ok {
		return
	}
	delete(c.responseIDs, id)
	delete(c.unanswered[ref.sid], ref.arrival)
	if len(c.unanswered[ref.sid]) == 0 {
		delete(c.unanswered, ref.sid)
	}
	c.response.Broadcast()
}

// This orders answers only. Cancel waits for earlier prompts' commits, not answers.
func (c *conn) awaitEarlierResponses(sid string, arrival int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.ctx.Err() == nil {
		earlier := false
		for pending := range c.unanswered[sid] {
			if pending < arrival {
				earlier = true
				break
			}
		}
		if !earlier {
			return
		}
		c.response.Wait()
	}
}

func (c *conn) clearLocked(sid string, arrival int64) {
	p, ok := c.uncommitted[sid][arrival]
	if !ok {
		return
	}
	close(p.done)
	delete(c.uncommitted[sid], arrival)
	if len(c.uncommitted[sid]) == 0 {
		delete(c.uncommitted, sid)
	}
	if ref, ok := c.promptIDs[p.id]; ok && ref == (promptRef{sid: sid, arrival: arrival}) {
		delete(c.promptIDs, p.id)
	}
}

func (c *conn) awaitPrompts(ctx context.Context, sid string, arrival int64) {
	c.mu.Lock()
	var earlier []chan struct{}
	for a, p := range c.uncommitted[sid] {
		if a < arrival {
			earlier = append(earlier, p.done)
		}
	}
	c.mu.Unlock()
	if len(earlier) == 0 {
		return
	}
	timeout := time.NewTimer(promptCommitWait)
	defer timeout.Stop()
	for _, done := range earlier {
		select {
		case <-done:
		case <-timeout.C:
			c.g.opts.Logger.Warn("gateway: a cancel stopped waiting for an earlier prompt's input", "session", sid)
			return
		case <-ctx.Done():
			return
		}
	}
}

func arrivalOf(meta acp.Meta) int64 {
	var arrival int64
	if raw, ok := meta[arrivalKey]; ok {
		_ = json.Unmarshal(raw, &arrival)
	}
	return arrival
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
	c.response.Broadcast()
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

func (c *conn) streamFor(sid uuid.UUID, next int64, actor event.Actor, parent uuid.UUID) *stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.streams[sid]; ok {
		if parent != uuid.Nil && s.actor == actor {
			s.parent.CompareAndSwap(nil, &parent)
		}
		return s
	}
	s := newStream(c, sid, next, actor, parent)
	if c.ctx.Err() != nil {
		return s
	}
	c.streams[sid] = s
	c.g.attach(s)
	go s.pump()
	return s
}

// Initialize advertises the harness's capabilities. Only clients that opt into Legion receive
// its notifications: other clients may answer an unknown notification with an error. JetBrains
// AIR rewind requires separate opt-in.
func (c *conn) Initialize(_ context.Context, params acp.InitializeRequest) (_ acp.InitializeResponse, err error) {
	defer c.asRefusal(&err)
	_, optedIn := params.ClientCapabilities.Meta[legionacp.KeyExtensions]
	var jetbrains legionacp.JetBrainsCapabilities
	rewind := params.ClientCapabilities.Meta.Get(legionacp.AirMetaKey, &jetbrains) == nil &&
		jetbrains.AIR.Version >= 1 && slices.Contains(jetbrains.AIR.Capabilities, legionacp.AirCapabilityRewind)
	c.mu.Lock()
	c.legion = optedIn
	c.airRewind = rewind
	c.caps = projectionCaps{subagents: params.ClientCapabilities.Subagents != nil}
	if session := params.ClientCapabilities.Session; session != nil {
		c.caps.compaction = session.Compaction != nil
		c.caps.notices = session.Notices != nil
	}
	c.mu.Unlock()
	caps := acp.AgentCapabilities{
		LoadSession:        true,
		PromptCapabilities: acp.PromptCapabilities{Image: true, EmbeddedContext: true},
		SessionCapabilities: acp.SessionCapabilities{
			Close:  &acp.SessionCloseCapabilities{},
			Fork:   &acp.SessionForkCapabilities{},
			List:   &acp.SessionListCapabilities{},
			Resume: &acp.SessionResumeCapabilities{},
		},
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
	if rewind {
		if err := resp.Meta.Set(legionacp.AirMetaKey, legionacp.RewindCapability()); err != nil {
			return acp.InitializeResponse{}, err
		}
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
	return acp.AuthenticateResponse{}, nil
}

// NewSession creates a session from its Legion _meta: an agent definition by name
// (legionacp.KeyAgent) or by its text (legionacp.KeyAgentDefinition, stored by digest), never
// both; a workspace (legionacp.KeyWorkspace, where null means none, else the cwd on the gateway's
// executor, else none); the tools; and a delivery id, the session's key, under which a repeated
// session/new answers the first session.
func (c *conn) NewSession(ctx context.Context, params acp.NewSessionRequest) (_ acp.NewSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.NewSessionResponse{}, actorError("", actor, err)
	}
	var (
		spec       sessionlog.SessionSpec
		definition *legionacp.AgentDefinition
		workspace  *legionacp.WorkspaceRef
	)
	spec.MCPServers, err = clientMCPServers(params.McpServers)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	for key, v := range map[string]any{legionacp.KeyAgent: &spec.Agent, legionacp.KeyAgentDefinition: &definition, legionacp.KeyWorkspace: &workspace, legionacp.KeyTools: &spec.Tools, legionacp.KeyDeliveryID: &spec.Key, legionacp.KeyBudgetKey: &spec.BudgetKey} {
		if err := metaValue(params.Meta, key, v); err != nil {
			return acp.NewSessionResponse{}, err
		}
	}
	if _, sent := params.Meta[legionacp.KeyCreationAttempt]; sent {
		if actor != event.Service("dispatch") {
			return acp.NewSessionResponse{}, logError(uuid.Nil, sessionlog.ErrForbidden)
		}
		if err := metaValue(params.Meta, legionacp.KeyCreationAttempt, &spec.CreationAttempt); err != nil {
			return acp.NewSessionResponse{}, err
		}
		if spec.CreationAttempt == nil || *spec.CreationAttempt == uuid.Nil {
			return acp.NewSessionResponse{}, invalidParams("%s must be a nonzero UUID", legionacp.KeyCreationAttempt)
		}
	}
	if spec.BudgetKey != "" {
		if actor != event.Service("dispatch") {
			return acp.NewSessionResponse{}, actorRefusal("", legionacp.ErrForbidden, "only the Dispatch service may set "+legionacp.KeyBudgetKey)
		}
		if c.g.opts.BudgetLimit == nil || c.g.opts.BudgetLimit(spec.BudgetKey) == 0 {
			return acp.NewSessionResponse{}, invalidParams("%s does not match a configured daily budget", legionacp.KeyBudgetKey)
		}
	}
	_, named := params.Meta[legionacp.KeyWorkspace]
	if workspace == nil && !named && params.Cwd != "" && c.g.opts.Executor != "" {
		workspace = &legionacp.WorkspaceRef{ExecutorID: c.g.opts.Executor, Dir: params.Cwd}
	}
	spec.Workspace, err = c.g.bindWorkspace(ctx, workspace)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	switch {
	case spec.Agent != "" && definition != nil:
		return acp.NewSessionResponse{}, invalidParams("session/new names both %s and %s; name an agent definition or carry one, not both", legionacp.KeyAgent, legionacp.KeyAgentDefinition)
	case definition != nil:
		if definition.Name == "" || definition.Body == "" {
			return acp.NewSessionResponse{}, invalidParams("%s needs a name and a body", legionacp.KeyAgentDefinition)
		}
		body := []byte(definition.Body)
		parsed, err := agentdef.Parse(body)
		if err == nil {
			err = bundle.ValidateClientDefinition(parsed)
		}
		if err != nil {
			return acp.NewSessionResponse{}, invalidParams("%s: %v", legionacp.KeyAgentDefinition, err)
		}
		if spec.BudgetKey != "" {
			if err := c.g.opts.Deployment.RequirePrices(parsed); err != nil {
				return acp.NewSessionResponse{}, invalidParams("%s: %v", legionacp.KeyAgentDefinition, err)
			}
		}
		digest, err := c.g.log.PutAgentDefinition(ctx, definition.Name, body)
		if err != nil {
			return acp.NewSessionResponse{}, fmt.Errorf("store the agent definition: %w", err)
		}
		spec.Agent, spec.AgentDigest = definition.Name, digest
		spec.AgentOrigin = "embedded:" + definition.Name
	case spec.Agent == "":
		spec.Agent = c.g.opts.Agent
		if spec.Agent == "" {
			return acp.NewSessionResponse{}, invalidParams("session/new needs an agent definition or a default set by harness.gateway.agent or --agent")
		}
	}
	if definition == nil && spec.BudgetKey != "" {
		if c.g.opts.Agents == nil {
			return acp.NewSessionResponse{}, invalidParams("no definition loader is configured for agent %q", spec.Agent)
		}
		body, _, err := c.g.opts.Agents(spec.Agent)
		if err != nil {
			return acp.NewSessionResponse{}, invalidParams("agent %q: %v", spec.Agent, err)
		}
		parsed, err := agentdef.Parse(body)
		if err == nil {
			err = c.g.opts.Deployment.RequirePrices(parsed)
		}
		if err != nil {
			return acp.NewSessionResponse{}, invalidParams("agent %q: %v", spec.Agent, err)
		}
	}
	sid, err := c.g.log.Create(ctx, actor, spec)
	if err != nil {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil && snap.Head.QuarantineReason == "" {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	if !c.optedIn() {
		if err := c.advertiseCommands(ctx, sid); err != nil {
			return acp.NewSessionResponse{}, err
		}
	}
	if err := c.attachSubagents(ctx, sid, actor, "", true); err != nil {
		return acp.NewSessionResponse{}, err
	}
	c.streamFor(sid, snap.Head.HeadSeq+1, actor, uuid.Nil)
	return acp.NewSessionResponse{SessionId: acp.SessionId(sid.String())}, nil
}

func (g *Gateway) bindWorkspace(ctx context.Context, requested *legionacp.WorkspaceRef) (*event.WorkspaceRef, error) {
	if requested == nil {
		return nil, nil
	}
	id := requested.ExecutorID
	dir := g.opts.LocalWorkdir
	if id != g.opts.Executor || dir == "" {
		var err error
		dir, err = g.log.ExecutorWorkdir(ctx, id)
		if errors.Is(err, sessionlog.ErrNoExecutor) {
			return nil, invalidParams("workspace executor %q has not registered a workdir", id)
		}
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsAbs(dir) || !filepath.IsAbs(requested.Dir) || filepath.Clean(requested.Dir) != dir {
		return nil, invalidParams("workspace directory %q does not match executor %q's workdir", requested.Dir, id)
	}
	return &event.WorkspaceRef{ExecutorID: id, Dir: dir}, nil
}

// LoadSession replays the session to the client from its newest checkpoint, never its whole
// log: the checkpoint's window items, which stand for everything it covers, then each event
// after them. With legionacp.KeyAfterSeq at or past what the checkpoint covers, it replays only
// the events after that seq, for a client that saw the rest.
func (c *conn) LoadSession(ctx context.Context, params acp.LoadSessionRequest) (_ acp.LoadSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.LoadSessionResponse{}, actorError(string(params.SessionId), actor, err)
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	var afterSeq *int64
	if err := metaValue(params.Meta, legionacp.KeyAfterSeq, &afterSeq); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	if err := refuseAttachMCP(params.McpServers); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	snap, err := c.g.log.Load(ctx, sid)
	if snap.Head.Spec.Parent != nil {
		return acp.LoadSessionResponse{}, invalidParams("session/load cannot attach to a subagent")
	}
	if stop := snap.Head.UnreadableAt; stop > 0 {
		r := replayer{c: c, sid: sid, actor: actor}
		next := int64(1)
		if afterSeq != nil && *afterSeq >= 0 && *afterSeq < stop {
			next = *afterSeq + 1
		}
		for next < stop {
			events, err := c.g.log.Range(ctx, sid, next, min(next+pageSize, stop)-1)
			if err != nil {
				return acp.LoadSessionResponse{}, logError(sid, err)
			}
			if len(events) == 0 {
				break
			}
			for _, ev := range events {
				if err := r.event(ctx, ev); err != nil {
					return acp.LoadSessionResponse{}, err
				}
				next = ev.Seq + 1
			}
		}
		c.streamFor(sid, snap.Head.HeadSeq+1, actor, uuid.Nil)
		resp := acp.LoadSessionResponse{}
		if err := resp.Meta.Set(legionacp.KeyLoad, legionacp.LoadResult{HeadSeq: snap.Head.HeadSeq, ReplayStoppedAt: stop}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
		if err := c.loadQuarantine(&resp, snap.Head.QuarantineReason); err != nil {
			return acp.LoadSessionResponse{}, err
		}
		return resp, nil
	}
	if err != nil {
		return acp.LoadSessionResponse{}, logError(sid, err)
	}
	if err := c.attachSubagents(ctx, sid, actor, "", afterSeq != nil); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	replay := replayPlan(snap, afterSeq)
	r := replayer{c: c, sid: sid, actor: actor}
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
	if !c.optedIn() {
		if err := c.advertiseCommands(ctx, sid); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	c.streamFor(sid, snap.Head.HeadSeq+1, actor, uuid.Nil)
	resp := acp.LoadSessionResponse{}
	if err := resp.Meta.Set(legionacp.KeyLoad, legionacp.LoadResult{
		HeadSeq: snap.Head.HeadSeq, FromCheckpoint: replay.checkpoint != nil, BytesRead: snap.BytesRead, RowsRead: snap.Rows,
	}); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	if err := c.loadQuarantine(&resp, snap.Head.QuarantineReason); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	return resp, nil
}

func (c *conn) loadQuarantine(resp *acp.LoadSessionResponse, reason string) error {
	if reason != "" && c.optedIn() {
		return resp.Meta.Set(legionacp.KeyQuarantineReason, reason)
	}
	return nil
}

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
		for i, ev := range snap.Tail {
			if ev.Seq > *afterSeq {
				return replay{events: snap.Tail[i:]}
			}
		}
		return replay{}
	}
	var evs []event.Event
	for _, ev := range snap.Tail {
		if ev.Kind != event.KindCheckpoint {
			evs = append(evs, ev)
		}
	}
	return replay{checkpoint: snap.Checkpoint, events: evs}
}

// Prompt commits one wake input per delivery id. After it commits, the answer waits on the
// connection context: the SDK may cancel the request when a cancel or a newer prompt arrives,
// before the log says how this input ended. An input held back by a rewind has not committed yet
// and waits on the request context until it can append.
// Prompts always wake; a quiet input goes through legionacp.MethodSubmit, which answers at once.
// deliveryReader gives a prompt without an explicit delivery ID one based on the JSON-RPC
// request ID, so retries of the same request on the connection commit only one input.
func (c *conn) Prompt(ctx context.Context, params acp.PromptRequest) (_ acp.PromptResponse, err error) {
	defer c.asRefusal(&err)
	arrival := arrivalOf(params.Meta)
	ordered := true
	defer func() {
		if ordered {
			c.awaitEarlierResponses(string(params.SessionId), arrival)
		}
	}()
	defer c.committed(string(params.SessionId), arrival)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.PromptResponse{}, actorError(string(params.SessionId), actor, err)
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
		return acp.PromptResponse{}, invalidParams("session/prompt always wakes its session; send a quiet input with %s", legionacp.MethodSubmit)
	}
	in, err := promptInput(params.Prompt, meta.deliveryID, nil, meta.source)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	in.Prompt = true
	if err := c.g.log.Permit(c.ctx, sid, actor, access.Read); err != nil {
		return acp.PromptResponse{}, logError(sid, err)
	}
	c.mu.Lock()
	s := c.streams[sid]
	c.mu.Unlock()
	if s != nil {
		select {
		case <-s.failed:
			if s.failure != nil {
				return acp.PromptResponse{}, s.failure
			}
		default:
		}
	}
	if in.Source == event.SourceACP {
		if response, handled, err := c.slashCommand(c.ctx, actor, sid, in.DeliveryID, params.Prompt); handled {
			ordered = false
			return response, err
		}
	}
	c.own(in.DeliveryID)
	seq, dup, err := c.appendPrompt(c.ctx, ctx, sid, actor, in, sessionlog.AppendOpts{RequireRunnable: true})
	c.committed(string(params.SessionId), arrival)
	if errors.Is(err, context.Canceled) && ctx.Err() == context.Canceled && c.ctx.Err() == nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}
	if err != nil {
		return acp.PromptResponse{}, logError(sid, err)
	}
	end, err := c.waitTurn(sid, seq, dup, actor)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if end.ended {
		return acp.PromptResponse{}, endedError(sid, fmt.Sprintf("the session ended at seq %d before a turn took input %d", end.seq, seq))
	}
	if end.rewound {
		resp := acp.PromptResponse{StopReason: acp.StopReasonCancelled}
		if err := resp.Meta.Set(legionacp.KeyRewoundAt, end.seq); err != nil {
			return acp.PromptResponse{}, err
		}
		return resp, nil
	}
	reason, _ := legionacp.StopReason(string(end.body.Code))
	resp := acp.PromptResponse{StopReason: reason, Usage: usage(end.body.Usage)}
	note := turnEndedNote(sid, end.seq, end.body)
	note.InputSeq = seq
	if err := resp.Meta.Set(legionacp.KeyTurnEnded, note); err != nil {
		return acp.PromptResponse{}, err
	}
	return resp, nil
}

// waitTurn waits for the end that answers input seq of sid: the turn_ended that lists it, or the
// session's end. A connection that streams sid waits on its stream. One that does not starts a
// stream from seq, so the pump reads every event after the input; for a repeat of an input that
// may be old, or of a session whose stream already sent the end and retired, it first reads the
// events after the input itself, and starts the stream after them, so the client is not sent the
// session's history.
func (c *conn) waitTurn(sid uuid.UUID, seq int64, dup bool, actor event.Actor) (turnEnd, error) {
	c.mu.Lock()
	s, ok := c.streams[sid]
	retired := c.ended[sid]
	c.mu.Unlock()
	if !ok && (dup || retired) {
		end, found, next, err := c.scanEnd(sid, seq)
		if err != nil || found {
			return end, err
		}
		s = c.directStream(sid, next, actor)
	} else if !ok {
		s = c.directStream(sid, seq, actor)
	}
	return s.waitTurn(c.ctx, seq)
}

func (c *conn) directStream(sid uuid.UUID, next int64, actor event.Actor) *stream {
	// Do not create a direct child stream between the attachment's lookup and
	// its snapshot announcement.
	c.childMu.Lock()
	defer c.childMu.Unlock()
	return c.streamFor(sid, next, actor, uuid.Nil)
}

func (c *conn) scanEnd(sid uuid.UUID, seq int64) (turnEnd, bool, int64, error) {
	next := seq + 1
	for {
		evs, err := c.g.log.Range(c.ctx, sid, next, next+pageSize-1)
		if err != nil {
			return turnEnd{}, false, 0, logError(sid, err)
		}
		for _, ev := range evs {
			if end, ok := answers(ev, seq); ok {
				return end, true, 0, nil
			}
			next = ev.Seq + 1
		}
		if len(evs) < pageSize {
			return turnEnd{}, false, next, nil
		}
	}
}

func answers(ev event.Event, seq int64) (turnEnd, bool) {
	switch ev.Kind {
	case event.KindSessionEnded:
		return turnEnd{seq: ev.Seq, ended: true}, true
	case event.KindTurnEnded:
		end, err := event.Decode[event.TurnEnded](ev.Body)
		if err == nil && slices.Contains(end.InputSeqs, seq) {
			return turnEnd{seq: ev.Seq, body: end}, true
		}
	case event.KindCheckpoint:
		if r := rewindRef(ev); r != nil && slices.Contains(r.ClearedInputs, seq) {
			return turnEnd{seq: ev.Seq, rewound: true}, true
		}
	}
	return turnEnd{}, false
}

func (c *conn) appendRequest(ctx context.Context, sid uuid.UUID, actor event.Actor, kind event.Kind, body any, opts sessionlog.AppendOpts) (int64, bool, error) {
	seq, dup, err := c.appendRequestWithWait(ctx, ctx, sid, actor, kind, body, opts)
	if err != nil {
		return 0, false, logError(sid, err)
	}
	return seq, dup, nil
}

func (c *conn) appendRequestWithWait(ctx, waitCtx context.Context, sid uuid.UUID, actor event.Actor, kind event.Kind, body any, opts sessionlog.AppendOpts) (int64, bool, error) {
	ev, err := event.New(kind, event.AuthorGateway, body)
	if err != nil {
		return 0, false, err
	}
	for {
		seq, dup, err := c.g.log.AppendInput(ctx, sid, actor, ev, opts)
		if !errors.Is(err, sessionlog.ErrRewinding) {
			return seq, dup, err
		}
		if err := c.waitForRewinds(waitCtx, sid); err != nil {
			return 0, false, err
		}
		// After the first refusal the input is still uncommitted, so cancellation also
		// stops a retry racing the rewind checkpoint.
		ctx = waitCtx
	}
}

// Cancel appends a cancel request, which the session's driver applies to the turn running when
// it reads it. It commits after the inputs of the prompts this connection read before it, so it
// cancels the turn they start. session/cancel is a notification, with no JSON-RPC id to derive a
// delivery id from, so each gets a new one.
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

// CloseSession asks the session's driver to end it, as legionacp.MethodClose does.
func (c *conn) CloseSession(ctx context.Context, params acp.CloseSessionRequest) (_ acp.CloseSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.CloseSessionResponse{}, actorError(string(params.SessionId), actor, err)
	}
	var deliveryID string
	if err := metaValue(params.Meta, legionacp.KeyDeliveryID, &deliveryID); err != nil {
		return acp.CloseSessionResponse{}, err
	}
	committed, err := c.closeSession(ctx, actor, legionacp.CloseParams{SessionID: string(params.SessionId), Reason: acp.AgentMethodSessionClose, DeliveryID: deliveryID})
	var resp acp.CloseSessionResponse
	if err == nil && committed.QuarantineReason != "" {
		err = resp.Meta.Set(legionacp.KeyQuarantineReason, committed.QuarantineReason)
	}
	return resp, err
}

func (c *conn) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, methodNotFound(acp.AgentMethodLogout)
}

func (c *conn) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, methodNotFound(acp.AgentMethodSessionDelete)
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

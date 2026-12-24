package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// conn is the ACP agent of one client connection: the sessions it streams, each with the stream
// that carries the session's events to the client.
type conn struct {
	g *Gateway
	// id names the connection in the delivery id a request that names none gets (deliveryReader).
	id      uuid.UUID
	callers []tokenCaller
	// side is the connection's client side; ready closes once it is set.
	side  *acp.AgentSideConnection
	ready chan struct{}
	// ctx ends when the connection does. A prompt waits for its turn on it rather than on its own
	// request's context, which session/cancel ends before the turn has ended.
	ctx       context.Context
	cancel    context.CancelCauseFunc
	liveBytes atomic.Int64 // live update charges across all this client's sessions

	mu      sync.Mutex
	streams map[uuid.UUID]*stream
	// ended is each session whose stream sent its end and retired: the end the stream sent was
	// the last, so a prompt that waits on the session reads the log for its answer (waitTurn)
	// rather than stream the session's events to the client again.
	ended map[uuid.UUID]bool
	// mine holds the delivery ids of the inputs this connection sent, oldest first: the client
	// shows those itself, so its streams do not send them back.
	mine []string
	// actor is set at most once: by stdio configuration or the first successful authenticate.
	actor  event.Actor
	legion bool
	// arrivals counts the prompt and cancel lines the connection read, in the order it read them;
	// uncommitted holds, by session id, the prompts read whose input has not committed yet, by
	// arrival (ordered); promptIDs finds one of them by its JSON-RPC id (responseWatch).
	arrivals    int64
	uncommitted map[string]map[int64]*pendingPrompt
	promptIDs   map[string]promptRef
}

// pendingPrompt is a prompt read whose input has not committed: done closes when it has, or when
// it never will.
type pendingPrompt struct {
	done chan struct{}
	id   string
}

// promptRef names a pending prompt: its session and its arrival.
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
	return &conn{
		g: g, id: uuid.New(), callers: callers, actor: actor, ready: make(chan struct{}), ctx: ctx, cancel: cancel,
		streams: map[uuid.UUID]*stream{}, ended: map[uuid.UUID]bool{}, uncommitted: map[string]map[int64]*pendingPrompt{}, promptIDs: map[string]promptRef{},
	}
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

// arrivalKey is the _meta key under which deliveryReader hands a prompt or cancel its arrival on
// the connection. It never leaves the process: the reader sets it on every such line, over any
// value the client sent.
const arrivalKey = "dev.theorem.legion.gateway/arrival"

// promptCommitWait bounds how long a cancel waits for the inputs of the prompts that arrived before
// it to commit. Every prompt the SDK answers is cleared at once (responded), so the bound holds
// only for a prompt that gets no answer at all.
const promptCommitWait = 10 * time.Second

// arrive records a prompt or cancel line for session sid as the reader reads it, and answers its
// arrival. A prompt, of JSON-RPC id id, stays uncommitted until its handler calls committed or the
// SDK answers it (responded).
//
// The SDK runs each request on a goroutine of its own and notifications on another queue, so a
// session/cancel sent right after a session/prompt can reach the log before the prompt's input,
// and cancel no turn. A prompt is the one input whose answer does not tell the client that it
// committed, so a client cannot wait for that; the cancel waits instead (awaitPrompts).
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
		}
	}
	return c.arrivals
}

// committed says the prompt of arrival for sid has committed its input, or never will.
func (c *conn) committed(sid string, arrival int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked(sid, arrival)
}

// responded says the SDK answered the request of JSON-RPC id id. The answer to a prompt comes
// after its handler returned, or instead of the handler, when the SDK refused the request before
// it, so either way the prompt commits nothing more.
func (c *conn) responded(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ref, ok := c.promptIDs[id]; ok {
		c.clearLocked(ref.sid, ref.arrival)
	}
}

// pendingPrompts says whether any prompt read has not committed.
func (c *conn) pendingPrompts() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.promptIDs) > 0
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

// awaitPrompts waits until each prompt for sid that arrived before arrival has committed its input,
// for at most promptCommitWait.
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

// arrivalOf reads the arrival deliveryReader gave a line, 0 for none.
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

// The stream sends live events for sid without another authorization check. Open it only after
// creating sid or obtaining read permission for the request's actor.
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
	if len(params.McpServers) > 0 {
		return acp.NewSessionResponse{}, invalidParams("this harness takes no MCP servers from the client yet")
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
		return acp.NewSessionResponse{}, invalidParams("session/new names both %s and %s; name an agent definition or carry one, not both", legionacp.KeyAgent, legionacp.KeyAgentDefinition)
	case definition != nil:
		if definition.Name == "" || definition.Body == "" {
			return acp.NewSessionResponse{}, invalidParams("%s needs a name and a body", legionacp.KeyAgentDefinition)
		}
		// A definition the driver cannot parse, a skill name that would leave the skill
		// directories among its faults, is refused here rather than at the session's first prompt.
		if _, err := agentdef.Parse([]byte(definition.Body)); err != nil {
			return acp.NewSessionResponse{}, invalidParams("%s: %v", legionacp.KeyAgentDefinition, err)
		}
		digest, err := c.g.log.PutAgentDefinition(ctx, definition.Name, []byte(definition.Body))
		if err != nil {
			return acp.NewSessionResponse{}, fmt.Errorf("store the agent definition: %w", err)
		}
		spec.Agent, spec.AgentDigest = definition.Name, digest
		spec.AgentOrigin = "embedded:" + definition.Name
	case spec.Agent == "":
		spec.Agent = c.g.opts.Agent
	}
	_, named := params.Meta[legionacp.KeyWorkspace]
	switch {
	case workspace != nil:
		spec.Workspace = &event.WorkspaceRef{ExecutorID: workspace.ExecutorID, Dir: workspace.Dir}
	case !named && params.Cwd != "" && c.g.opts.Executor != "":
		spec.Workspace = &event.WorkspaceRef{ExecutorID: c.g.opts.Executor, Dir: params.Cwd}
	}
	sid, err := c.g.log.Create(ctx, actor, spec)
	if err != nil {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	snap, err := c.g.log.Load(ctx, sid)
	if err != nil && snap.Head.QuarantineReason == "" {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	c.stream(sid, snap.Head.HeadSeq+1)
	return acp.NewSessionResponse{SessionId: acp.SessionId(sid.String())}, nil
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
	snap, err := c.g.log.Load(ctx, sid)
	if stop := snap.Head.UnreadableAt; stop > 0 {
		r := c.newReplay(sid)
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
		c.stream(sid, snap.Head.HeadSeq+1)
		resp := acp.LoadSessionResponse{}
		if err := resp.Meta.Set(legionacp.KeyLoad, legionacp.LoadResult{HeadSeq: snap.Head.HeadSeq, ReplayStoppedAt: stop}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
		return resp, nil
	}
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

// Prompt commits the prompt as an input and answers when the turn that took it ends. The input
// is committed before anything else happens to it: a repeat of its delivery id appends nothing
// and waits for the same turn. The SDK ends this request's context on a session/cancel and when a
// newer prompt of the session arrives, but neither ends the turn, and no input is dropped: the
// prompt commits and waits on the connection's context, and a cancelled turn ends it cancelled.
// A prompt always wakes its session, so no prompt waits on a quiet input: a quiet input goes
// through legionacp.MethodSubmit, which answers at once. A prompt that names no delivery id has
// one from deliveryReader, so the client's retry of one JSON-RPC request is one input.
func (c *conn) Prompt(_ context.Context, params acp.PromptRequest) (_ acp.PromptResponse, err error) {
	defer c.asRefusal(&err)
	arrival := arrivalOf(params.Meta)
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
	c.own(in.DeliveryID)
	seq, dup, err := c.appendPrompt(c.ctx, sid, actor, in, sessionlog.AppendOpts{RequireRunnable: true})
	c.committed(string(params.SessionId), arrival)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	end, err := c.waitTurn(sid, seq, dup)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if end.ended {
		return acp.PromptResponse{}, endedError(sid, fmt.Sprintf("the session ended at seq %d before a turn took input %d", end.seq, seq))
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
func (c *conn) waitTurn(sid uuid.UUID, seq int64, dup bool) (turnEnd, error) {
	c.mu.Lock()
	s, ok := c.streams[sid]
	retired := c.ended[sid]
	c.mu.Unlock()
	if !ok && (dup || retired) {
		end, found, next, err := c.scanEnd(sid, seq)
		if err != nil || found {
			return end, err
		}
		s = c.stream(sid, next)
	} else if !ok {
		s = c.stream(sid, seq)
	}
	return s.waitTurn(c.ctx, seq)
}

// scanEnd reads sid's events after seq to the log's head for the end that answers input seq. It
// answers that end, or the seq after the last event it read.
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

// answers says whether ev ends the wait of input seq: a turn_ended that lists it, or a
// session_ended.
func answers(ev event.Event, seq int64) (turnEnd, bool) {
	switch ev.Kind {
	case event.KindSessionEnded:
		return turnEnd{seq: ev.Seq, ended: true}, true
	case event.KindTurnEnded:
		end, err := event.Decode[event.TurnEnded](ev.Body)
		if err == nil && slices.Contains(end.InputSeqs, seq) {
			return turnEnd{seq: ev.Seq, body: end}, true
		}
	}
	return turnEnd{}, false
}

// appendRequest commits a gateway input of kind with body to sid's log under opts. Each body names
// its delivery id: the log keeps one entry per delivery id and answers a repeat with its seq. The
// log refuses every gateway input to an ended session.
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

// sessionID reads an ACP session id, which this gateway gives out as the log's session UUID.
func sessionID(id acp.SessionId) (uuid.UUID, error) {
	sid, err := uuid.Parse(string(id))
	if err != nil {
		return uuid.Nil, invalidParams("session id %q is no session of this harness", id)
	}
	return sid, nil
}

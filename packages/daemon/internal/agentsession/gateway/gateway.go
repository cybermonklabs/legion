// Package gateway serves harness sessions to clients over ACP, the Agent Client Protocol (version
// 1). It commits client inputs, requests, and fork openings to the session log and streams
// committed events back to clients. Only a driver with the lease runs turns, so clients need no
// connection to a driver.
//
// ACP v1 has no delivery id, no wake flag and no turn-result code; the gateway reads them from
// session/prompt's _meta, answers them in Legion's methods and notification, and states these
// extensions in initialize, all under the names of package legionacp. Every error it answers
// carries a legionacp.ErrorData, and a turn's code becomes a stop reason through
// legionacp.StopReason.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Log is the part of the session log the gateway reads and writes. sessionlog.Log has it.
type Log interface {
	sessionlog.HistoryLog
	CreateFork(context.Context, uuid.UUID, event.Actor, sessionlog.SessionSpec, event.Event) (uuid.UUID, error)
	Checkpoint(context.Context, uuid.UUID, int64) (*event.Event, error)
	ConfirmRewound(context.Context, uuid.UUID, int64) (int64, error)
	Create(ctx context.Context, creator event.Actor, s sessionlog.SessionSpec) (uuid.UUID, error)
	AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts sessionlog.AppendOpts) (seq int64, dup bool, err error)
	Permit(ctx context.Context, sid uuid.UUID, actor event.Actor, action access.Action) error
	Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error)
	Newest(ctx context.Context, sid uuid.UUID, kind event.Kind, atOrBefore int64) (event.Event, bool, error)
	Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error)
	TurnAt(ctx context.Context, sid uuid.UUID, seq int64) (int, error)
	ListSessions(ctx context.Context, actor event.Actor, dir string, cursor *sessionlog.SessionCursor) ([]sessionlog.SessionEntry, error)
	Subagents(ctx context.Context, parent uuid.UUID, callID string) ([]uuid.UUID, error)
	Follow(ctx context.Context, subscriber string) (<-chan sessionlog.Notice, error)
	PutAgentDefinition(ctx context.Context, name string, body []byte) (digest string, err error)
	ExecutorWorkdir(ctx context.Context, id string) (string, error)
	InputAgent(ctx context.Context, sid uuid.UUID) (sessionlog.SessionSpec, []byte, *event.WindowHead, error)
}

// Options configure a Gateway.
type Options struct {
	Agent              string
	Agents             func(name string) (body []byte, path string, err error)
	Deployment         agentdef.Deployment
	BudgetLimit        func(key string) float64
	SkillDirs          []string
	Rules              []string
	Executor           string
	Version            string
	StdioActor         event.Actor
	Logger             *slog.Logger
	ConnectionActivity func(delta int)
	LocalWorkdir       string
}

// Gateway serves sessions over ACP. Each connection, over stdio or a network listener, gets its
// own ACP agent; every connection of one Gateway shares its log and its listener of commits.
type Gateway struct {
	log             Log
	opts            Options
	checkPromptSize bool
	stopped         chan struct{}

	mu                sync.Mutex
	streams           map[uuid.UUID]map[*stream]struct{}
	compactionWaiters map[uuid.UUID]map[chan struct{}]struct{}
	watchers          map[uuid.UUID]map[chan struct{}]struct{}
}

// ErrNoticesStopped ends the gateway's serving when the log's commit notices stop before its
// context ends: its clients' streams could no longer move.
var ErrNoticesStopped = errors.New("gateway: the log's commit notices stopped, so no stream can move")

var errLiveConnectionBudget = errors.New("gateway: ACP connection exceeded its 16 MiB pending live update budget")

// New is a Gateway on log. It follows the log's commits until ctx ends: the streams of every
// connection move only on them.
func New(ctx context.Context, log Log, opts Options) (*Gateway, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	notices, err := log.Follow(ctx, "gateway")
	if err != nil {
		return nil, fmt.Errorf("gateway: follow the log's commits: %w", err)
	}
	g := &Gateway{
		log: log, opts: opts, stopped: make(chan struct{}),
		streams:           make(map[uuid.UUID]map[*stream]struct{}),
		compactionWaiters: make(map[uuid.UUID]map[chan struct{}]struct{}),
		watchers:          make(map[uuid.UUID]map[chan struct{}]struct{}),
	}
	g.checkPromptSize = len(opts.Deployment.Providers) != 0
	go g.follow(ctx, notices)
	return g, nil
}

func (g *Gateway) follow(ctx context.Context, notices <-chan sessionlog.Notice) {
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-notices:
			if !ok {
				if ctx.Err() == nil {
					g.opts.Logger.Error(ErrNoticesStopped.Error())
					close(g.stopped)
				}
				return
			}
			if n.Wait != nil {
				g.Wait(n.Session, n.Wait.Turn, n.Wait.Until, n.Wait.Reason)
				continue
			}
			g.kickNotice(n.Session, n.StateChanged)
		}
	}
}

func (g *Gateway) kick(sid uuid.UUID) {
	g.kickNotice(sid, false)
}

func (g *Gateway) kickNotice(sid uuid.UUID, stateChanged bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if sid != uuid.Nil {
		for s := range g.streams[sid] {
			if stateChanged {
				s.kickState()
			} else {
				s.kickNow()
			}
		}
		wakeWatchers(g.watchers[sid])
		kickCompactionWaiters(g.compactionWaiters[sid])
		return
	}
	for _, streams := range g.streams {
		for s := range streams {
			s.kickState()
			s.kickNow()
		}
	}
	for _, waiters := range g.compactionWaiters {
		kickCompactionWaiters(waiters)
	}
	for _, watchers := range g.watchers {
		wakeWatchers(watchers)
	}
}

func wakeWatchers(watchers map[chan struct{}]struct{}) {
	for wake := range watchers {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (g *Gateway) attach(s *stream) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.streams[s.sid] == nil {
		g.streams[s.sid] = map[*stream]struct{}{}
	}
	g.streams[s.sid][s] = struct{}{}
}

func (g *Gateway) detach(s *stream) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.streams[s.sid], s)
	if len(g.streams[s.sid]) == 0 {
		delete(g.streams, s.sid)
	}
}

// waitOnSession uses the same commit notices as the client streams, without streaming events to
// a client that did not load the session. Register before reading to cover a racing commit.
func (g *Gateway) waitOnSession(ctx context.Context, sid uuid.UUID, read func() (bool, error)) error {
	wake := make(chan struct{}, 1)
	g.mu.Lock()
	if g.watchers[sid] == nil {
		g.watchers[sid] = map[chan struct{}]struct{}{}
	}
	g.watchers[sid][wake] = struct{}{}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.watchers[sid], wake)
		if len(g.watchers[sid]) == 0 {
			delete(g.watchers, sid)
		}
		g.mu.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if done, err := read(); done || err != nil {
			return err
		}
		select {
		case <-wake:
		case <-g.stopped:
			return ErrNoticesStopped
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (g *Gateway) waitForEvent(ctx context.Context, sid uuid.UUID, next int64, match func(event.Event) bool) (event.Event, error) {
	var found event.Event
	err := g.waitOnSession(ctx, sid, func() (bool, error) {
		for {
			events, err := g.log.Range(ctx, sid, next, next+pageSize-1)
			if err != nil {
				return false, err
			}
			for _, ev := range events {
				if match(ev) {
					found = ev
					return true, nil
				}
				next = ev.Seq + 1
			}
			if len(events) < pageSize {
				return false, nil
			}
		}
	})
	return found, err
}

// Only a driver in the gateway's process sees a reply while it streams; in separate processes
// the client sees committed events. Live updates never block the driver.

// Delta hands a piece of the reply streaming at turn and step to every connection streaming
// session; first identifies the beginning of this attempt, under the named lease.
func (g *Gateway) Delta(session uuid.UUID, turn, step int, thought bool, text string, epoch int64, first bool) {
	g.offer(session, live{turn: turn, step: step, thought: thought, text: text, epoch: epoch, first: first})
}

func (g *Gateway) ToolInput(session uuid.UUID, turn, step int, callID, name string, snapshot json.RawMessage, epoch int64) {
	g.offer(session, live{turn: turn, step: step, callID: callID, toolName: name, input: snapshot, epoch: epoch})
}

// AttemptFailed says the model's attempt at turn and step stopped part way and the next listed
// model answers instead. ACP cannot take back text a client already shows, so the client is told
// before the next model's text.
func (g *Gateway) AttemptFailed(session uuid.UUID, turn, step int, reason string) {
	g.offer(session, live{turn: turn, step: step, failed: true, text: reason})
}

// Wait says the turn waits until until, as for a provider's retry-after.
func (g *Gateway) Wait(session uuid.UUID, turn int, until time.Time, reason string) {
	g.offer(session, live{turn: turn, waitUntil: &until, text: reason})
}

// Committed moves the streams of ev's session at once, before the log's notice arrives.
func (g *Gateway) Committed(ev event.Event) {
	g.kick(ev.Session)
}

func (g *Gateway) offer(session uuid.UUID, l live) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for s := range g.streams[session] {
		s.offerLive(l)
	}
}

// ServeStdio serves one ACP connection that reads its client's messages from in and writes its
// own to out, as an agent a client starts as a child process does. The client started this
// process, so it needs no token. It returns when the client disconnects or ctx ends, or with
// ErrNoticesStopped when the log's commit notices stop.
func (g *Gateway) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	if !directActor(g.opts.StdioActor) {
		return fmt.Errorf("gateway: invalid stdio actor %q; name a person or service with harness.stdio_actor or --stdio-actor", g.opts.StdioActor)
	}
	return g.serve(ctx, in, out, nil, g.opts.StdioActor)
}

// Serve accepts ACP connections on ln, each carrying the same newline-delimited JSON-RPC as
// stdio, until ctx ends or the log's commit notices stop (ErrNoticesStopped); then it closes ln
// and every connection it accepted. A connection's client authenticates with its own caller token
// (legionacp.AuthMethodToken).
// A client following very many sessions should use several connections. If
// one socket exceeds its pending live update budget, the gateway logs the
// reason and closes that socket. A reconnect can read the durable log from
// the last sequence it applied.
func (g *Gateway) Serve(ctx context.Context, ln net.Listener, callers []access.Caller) error {
	if len(callers) == 0 {
		return errors.New("gateway: a listener needs at least one caller")
	}
	identities := make([]tokenCaller, 0, len(callers))
	seen := make(map[[sha256.Size]byte]event.Actor, len(callers))
	for i, caller := range callers {
		if !directActor(caller.Actor) {
			return fmt.Errorf("gateway: caller %d has invalid actor %q; name a person or service", i+1, caller.Actor)
		}
		if len(caller.Token) == 0 {
			return fmt.Errorf("gateway: caller %s has an empty token", caller.Actor)
		}
		sum := sha256.Sum256(caller.Token)
		if other, ok := seen[sum]; ok {
			return fmt.Errorf("gateway: callers %s and %s share a token", other, caller.Actor)
		}
		seen[sum] = caller.Actor
		identities = append(identities, tokenCaller{actor: caller.Actor, digest: sum})
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-ctx.Done():
		case <-g.stopped:
			cancel(ErrNoticesStopped)
		}
		_ = ln.Close()
	}()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("gateway: accept: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			stop := context.AfterFunc(ctx, func() { _ = nc.Close() })
			defer stop()
			defer nc.Close()
			_ = g.serve(ctx, nc, nc, identities, event.Actor{})
		}()
	}
}

func directActor(actor event.Actor) bool {
	return (actor.Kind == event.ActorPerson || actor.Kind == event.ActorService) && actor.Via == "" && actor.CanAct()
}

type tokenCaller struct {
	actor  event.Actor
	digest [sha256.Size]byte
}

func (g *Gateway) serve(ctx context.Context, in io.Reader, out io.Writer, callers []tokenCaller, actor event.Actor) error {
	if g.opts.ConnectionActivity != nil {
		g.opts.ConnectionActivity(1)
		defer g.opts.ConnectionActivity(-1)
	}
	c := newConn(ctx, g, callers, actor)
	defer c.close()
	inbound := newDeliveryReader(in, c.id, c.arrive, c.ready)
	inbound.logger = g.opts.Logger
	side := acp.NewAgentSideConnection(c, responseWatch{w: out, c: c}, inbound)
	side.SetLogger(g.opts.Logger)
	c.side = side
	close(c.ready)
	select {
	case <-side.Done():
		return nil
	case <-c.ctx.Done():
		cause := context.Cause(c.ctx)
		if errors.Is(cause, errLiveConnectionBudget) {
			g.opts.Logger.Warn("gateway: closing a slow ACP connection", "connection", c.id, "error", cause)
		}
		return cause
	case <-g.stopped:
		return ErrNoticesStopped
	}
}

type responseWatch struct {
	w io.Writer
	c *conn
}

func (r responseWatch) Write(p []byte) (int, error) {
	var id string
	if r.c.tracksResponses() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method *string         `json:"method"`
		}
		if json.Unmarshal(p, &msg) == nil && msg.Method == nil && len(msg.ID) > 0 {
			id = jsonRPCID(msg.ID)
			r.c.responded(id)
		}
	}
	n, err := r.w.Write(p)
	if id != "" && err == nil && n == len(p) {
		r.c.responseWritten(id)
	}
	return n, err
}

func jsonRPCID(raw json.RawMessage) string {
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return string(raw)
	}
	return compact.String()
}

const maxLine = 10 << 20

type deliveryReader struct {
	lines   *bufio.Scanner
	conn    uuid.UUID
	arrive  func(method, sid, id string) int64
	open    <-chan struct{}
	logger  *slog.Logger
	pending []byte
}

var (
	deliveryInMeta   = []string{acp.AgentMethodSessionPrompt, acp.AgentMethodSessionClose, acp.AgentMethodSessionNew, legionacp.MethodSteering}
	deliveryInParams = []string{legionacp.MethodSubmit, legionacp.MethodCompact, legionacp.MethodClose, legionacp.MethodWorkspace}
)

func newDeliveryReader(in io.Reader, conn uuid.UUID, arrive func(method, sid, id string) int64, open <-chan struct{}) *deliveryReader {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	return &deliveryReader{lines: lines, conn: conn, arrive: arrive, open: open}
}

func (r *deliveryReader) Read(p []byte) (int, error) {
	<-r.open
	for len(r.pending) == 0 {
		if !r.lines.Scan() {
			if err := r.lines.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		if line := r.rewrite(r.lines.Bytes()); len(line) != 0 {
			r.pending = append(line, '\n')
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *deliveryReader) rewrite(line []byte) []byte {
	out := bytes.Clone(line)
	var msg map[string]json.RawMessage
	var method string
	if json.Unmarshal(line, &msg) != nil {
		return out
	}
	if len(msg["method"]) == 0 && bytes.Equal(msg["id"], []byte("null")) && !bytes.Equal(msg["error"], []byte("null")) && len(msg["error"]) != 0 {
		if r.logger != nil {
			r.logger.Debug("gateway: ignored response without an id")
		}
		return nil
	}
	if json.Unmarshal(msg["method"], &method) != nil {
		return out
	}
	ordered := method == acp.AgentMethodSessionPrompt || method == acp.AgentMethodSessionCancel
	inMeta, inParams := slices.Contains(deliveryInMeta, method), slices.Contains(deliveryInParams, method)
	if !ordered && (!inMeta && !inParams || len(msg["id"]) == 0) {
		return out
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(msg["params"], &params) != nil || params == nil {
		return out
	}
	var meta map[string]json.RawMessage
	if raw, ok := params["_meta"]; ok && json.Unmarshal(raw, &meta) != nil {
		return out
	}
	if meta == nil {
		meta = map[string]json.RawMessage{}
	}
	if method == acp.AgentMethodSessionPrompt || method == legionacp.MethodSubmit || method == legionacp.MethodSteering {
		// The SDK drops unknown prompt fields, so carry the refusal signal in its metadata.
		if raw, ok := params[forbiddenInheritedHooks]; ok {
			meta[forbiddenInheritedHooks] = raw
		}
	}
	var err error
	if ordered {
		var sid, id string
		_ = json.Unmarshal(params["sessionId"], &sid)
		if len(msg["id"]) > 0 {
			id = jsonRPCID(msg["id"])
		}
		if meta[arrivalKey], err = json.Marshal(r.arrive(method, sid, id)); err != nil {
			return out
		}
	}
	if (inMeta || inParams) && len(msg["id"]) > 0 {
		id := string(msg["id"])
		var text string
		if json.Unmarshal(msg["id"], &text) == nil {
			id = text
		}
		delivery, err := json.Marshal("acp:" + r.conn.String() + ":" + id)
		if err != nil {
			return out
		}
		if inParams {
			if raw, ok := params["deliveryId"]; !ok || string(raw) == `""` || string(raw) == "null" {
				params["deliveryId"] = delivery
			}
		} else if _, ok := meta[legionacp.KeyDeliveryID]; !ok {
			meta[legionacp.KeyDeliveryID] = delivery
		}
	}
	if len(meta) > 0 {
		if params["_meta"], err = json.Marshal(meta); err != nil {
			return out
		}
	}
	if msg["params"], err = json.Marshal(params); err != nil {
		return out
	}
	rewritten, err := json.Marshal(msg)
	if err != nil {
		return out
	}
	return rewritten
}

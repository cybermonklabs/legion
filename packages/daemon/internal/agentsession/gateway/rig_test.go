package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type rig struct {
	t    *testing.T
	ctx  context.Context
	log  *sessionlog.PG
	g    *Gateway
	logs logBuffer
	dsn  string

	mu     sync.Mutex
	epochs map[uuid.UUID]int64
}

const testOwner = "test-owner@example.com"

const (
	forkDefinitionOrigin = "/driver/agents/default.md"
	forkDefinitionBody   = "---\nmodel: test\n---\nDefinition fixture.\n"
)

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: "/work", Version: "test", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, nil)
}

func newRigWith(t *testing.T, opts Options, cfg sessionlog.Config, wrap func(r *rig, log Log) Log) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	dsn := testdb.Database(t, "legion_gateway")
	log, err := sessionlog.Open(ctx, dsn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, ctx: ctx, log: log, epochs: map[uuid.UUID]int64{}}
	r.dsn = dsn
	var gatewayLog Log = log
	if wrap != nil {
		gatewayLog = wrap(r, log)
	}
	opts.Logger = slog.New(slog.NewJSONHandler(&r.logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if r.g, err = New(ctx, gatewayLog, opts); err != nil {
		t.Fatal(err)
	}
	return r
}

type hookedLog struct {
	Log
	before func(sid uuid.UUID)
}

func (h hookedLog) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts sessionlog.AppendOpts) (int64, bool, error) {
	if in.Kind == event.KindInput {
		h.before(sid)
	}
	return h.Log.AppendInput(ctx, sid, actor, in, opts)
}

type outsideBubbleLog struct {
	inner Log
	ctx   context.Context
	mu    sync.Mutex
	calls chan func()
	done  chan struct{}
}

var _ Log = (*outsideBubbleLog)(nil)

func (l *outsideBubbleLog) call(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls <- fn
	<-l.done
}

func (l *outsideBubbleLog) Create(_ context.Context, creator event.Actor, s sessionlog.SessionSpec) (sid uuid.UUID, err error) {
	l.call(func() { sid, err = l.inner.Create(l.ctx, creator, s) })
	return
}

func (l *outsideBubbleLog) AppendInput(_ context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts sessionlog.AppendOpts) (seq int64, dup bool, err error) {
	l.call(func() { seq, dup, err = l.inner.AppendInput(l.ctx, sid, actor, in, opts) })
	return
}

func (l *outsideBubbleLog) Permit(_ context.Context, sid uuid.UUID, actor event.Actor, action access.Action) (err error) {
	l.call(func() { err = l.inner.Permit(l.ctx, sid, actor, action) })
	return
}

func (l *outsideBubbleLog) Load(_ context.Context, sid uuid.UUID) (snap sessionlog.Snapshot, err error) {
	l.call(func() { snap, err = l.inner.Load(l.ctx, sid) })
	return
}

func (l *outsideBubbleLog) Head(_ context.Context, sid uuid.UUID) (h sessionlog.Head, err error) {
	l.call(func() { h, err = l.inner.Head(l.ctx, sid) })
	return
}

func (l *outsideBubbleLog) ListSessions(_ context.Context, actor event.Actor, dir string, cursor *sessionlog.SessionCursor) (entries []sessionlog.SessionEntry, err error) {
	l.call(func() { entries, err = l.inner.ListSessions(l.ctx, actor, dir, cursor) })
	return
}

func (l *outsideBubbleLog) Subagents(_ context.Context, parent uuid.UUID, callID string) (children []uuid.UUID, err error) {
	l.call(func() { children, err = l.inner.Subagents(l.ctx, parent, callID) })
	return
}

func (l *outsideBubbleLog) TurnAt(_ context.Context, sid uuid.UUID, seq int64) (turn int, err error) {
	l.call(func() { turn, err = l.inner.TurnAt(l.ctx, sid, seq) })
	return
}

func (l *outsideBubbleLog) Range(_ context.Context, sid uuid.UUID, from, to int64) (evs []event.Event, err error) {
	l.call(func() { evs, err = l.inner.Range(l.ctx, sid, from, to) })
	return
}

// This test drives the connection, not the commit listener. The stream still
// reads from PostgreSQL when it starts.
func (*outsideBubbleLog) Follow(context.Context, string) (<-chan sessionlog.Notice, error) {
	return nil, nil
}

func (l *outsideBubbleLog) CreateFork(_ context.Context, id uuid.UUID, actor event.Actor, spec sessionlog.SessionSpec, open event.Event) (sid uuid.UUID, err error) {
	l.call(func() { sid, err = l.inner.CreateFork(l.ctx, id, actor, spec, open) })
	return
}

func (l *outsideBubbleLog) Checkpoint(_ context.Context, sid uuid.UUID, at int64) (ev *event.Event, err error) {
	l.call(func() { ev, err = l.inner.Checkpoint(l.ctx, sid, at) })
	return
}

func (l *outsideBubbleLog) Checkpoints(_ context.Context, sid uuid.UUID) (refs []sessionlog.CheckpointRef, err error) {
	l.call(func() { refs, err = l.inner.Checkpoints(l.ctx, sid) })
	return
}

func (l *outsideBubbleLog) Line(_ context.Context, sid uuid.UUID, at int64) (line []sessionlog.SeqRange, err error) {
	l.call(func() { line, err = l.inner.Line(l.ctx, sid, at) })
	return
}

func (l *outsideBubbleLog) Raw(_ context.Context, sid uuid.UUID, seq int64) (raw []byte, err error) {
	l.call(func() { raw, err = l.inner.Raw(l.ctx, sid, seq) })
	return
}

func (l *outsideBubbleLog) Newest(_ context.Context, sid uuid.UUID, kind event.Kind, at int64) (ev event.Event, found bool, err error) {
	l.call(func() { ev, found, err = l.inner.Newest(l.ctx, sid, kind, at) })
	return
}

func (l *outsideBubbleLog) ConfirmRewound(_ context.Context, sid uuid.UUID, request int64) (seq int64, err error) {
	l.call(func() { seq, err = l.inner.ConfirmRewound(l.ctx, sid, request) })
	return
}

func (l *outsideBubbleLog) PutAgentDefinition(_ context.Context, name string, body []byte) (digest string, err error) {
	l.call(func() { digest, err = l.inner.PutAgentDefinition(l.ctx, name, body) })
	return
}

func (l *outsideBubbleLog) InputAgent(_ context.Context, sid uuid.UUID) (spec sessionlog.SessionSpec, body []byte, head *event.WindowHead, err error) {
	l.call(func() { spec, body, head, err = l.inner.InputAgent(l.ctx, sid) })
	return
}

func (l *outsideBubbleLog) ExecutorWorkdir(_ context.Context, id string) (dir string, err error) {
	l.call(func() { dir, err = l.inner.ExecutorWorkdir(l.ctx, id) })
	return
}

func errorData(t *testing.T, err error) (int, legionacp.ErrorData) {
	t.Helper()
	var re *acp.RequestError
	if !errors.As(err, &re) {
		t.Fatalf("got %v, want a JSON-RPC error", err)
	}
	var data legionacp.ErrorData
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("the error %v has no legionacp data: %v", err, err)
	}
	return re.Code, data
}

func (r *rig) dialStdio() *client {
	r.t.Helper()
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = r.g.ServeStdio(r.ctx, agentEnd, agentEnd) }()
	r.t.Cleanup(func() { _ = clientEnd.Close(); _ = agentEnd.Close() })
	return newClient(r.t, r.ctx, clientEnd)
}

const testToken = "rig-token"

func (r *rig) dialTCP() *client {
	r.t.Helper()
	c := r.dialListener()
	c.token = testToken
	return c
}

func (r *rig) dialListener() *client {
	r.t.Helper()
	return r.dial(r.listen([]access.Caller{{Actor: event.Person(testOwner), Token: []byte(testToken)}}))
}

func (r *rig) listen(callers []access.Caller) net.Addr {
	r.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = ln.Close() })
	go func() {
		defer ln.Close()
		_ = r.g.Serve(r.ctx, ln, callers)
	}()
	return ln.Addr()
}

func (r *rig) dial(addr net.Addr) *client {
	r.t.Helper()
	nc, err := (&net.Dialer{}).DialContext(r.ctx, addr.Network(), addr.String())
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = nc.Close() })
	return newClient(r.t, r.ctx, nc)
}

func (r *rig) write(sid uuid.UUID, evs ...event.Event) []int64 {
	r.t.Helper()
	if len(evs) == 1 && evs[0].Kind == event.KindToolResult && evs[0].Author == event.AuthorExecutor {
		seqs, err := r.log.AppendResult(r.ctx, sid, evs...)
		if err != nil {
			r.t.Fatal(err)
		}
		return seqs
	}
	epoch := r.driverEpoch(sid)
	seqs, err := r.log.Write(r.ctx, sid, epoch, evs...)
	if err != nil {
		r.t.Fatal(err)
	}
	return seqs
}

func (r *rig) driverEpoch(sid uuid.UUID) int64 {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	epoch, ok := r.epochs[sid]
	if !ok {
		var err error
		if epoch, err = r.log.Acquire(r.ctx, sid, "test-driver"); err != nil {
			r.t.Fatal(err)
		}
		r.epochs[sid] = epoch
	}
	return epoch
}

func (r *rig) forkDefinitionMarker() *event.WindowDefinition {
	r.t.Helper()
	digest, err := r.log.PutAgentDefinition(r.ctx, "default", []byte(forkDefinitionBody))
	if err != nil {
		r.t.Fatal(err)
	}
	return &event.WindowDefinition{Origin: forkDefinitionOrigin, Digest: digest}
}

func (r *rig) startTurn(sid uuid.UUID, turn int, inputs ...int64) {
	r.t.Helper()
	r.write(sid, mustEvent(r.t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: turn, InputSeqs: inputs}))
}

func (r *rig) reply(sid uuid.UUID, turn, step int, text string) {
	r.t.Helper()
	r.write(sid, mustEvent(r.t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: turn, Step: step, Provider: "test", API: "test", Model: "test-model",
		Items: []event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: text}}}},
	}))
}

func (r *rig) endTurn(sid uuid.UUID, turn int, code event.TurnCode, inputs ...int64) int64 {
	r.t.Helper()
	return r.write(sid, mustEvent(r.t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: turn, Code: code, Model: "test-model", Usage: event.Usage{Input: 10, Output: 3}, InputSeqs: inputs}))[0]
}

func (r *rig) waitEvent(sid uuid.UUID, kind event.Kind, match func(event.Event) bool) event.Event {
	r.t.Helper()
	var found event.Event
	testwait.WithinPolling(r.t, 10*time.Second, testwait.Poll, "a "+string(kind)+" event in session "+sid.String(), func() bool {
		evs, err := r.log.Range(r.ctx, sid, 1, 1<<40)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, ev := range evs {
			if ev.Kind == kind && (match == nil || match(ev)) {
				found = ev
				return true
			}
		}
		return false
	})
	return found
}

func (r *rig) waitForPromptWaiters(sid uuid.UUID, seq int64, want int) {
	r.t.Helper()
	testwait.WithinPolling(r.t, 10*time.Second, testwait.Poll, "all prompts to wait for their turn", func() bool {
		r.g.mu.Lock()
		defer r.g.mu.Unlock()
		n := 0
		for s := range r.g.streams[sid] {
			s.mu.Lock()
			n += len(s.waiters[seq])
			s.mu.Unlock()
		}
		return n == want
	})
}

func (r *rig) waitInput(sid uuid.UUID, deliveryID string) int64 {
	r.t.Helper()
	return r.waitEvent(sid, event.KindInput, func(ev event.Event) bool {
		in, err := event.Decode[event.Input](ev.Body)
		return err == nil && in.DeliveryID == deliveryID
	}).Seq
}

func (r *rig) inputs(sid uuid.UUID, deliveryID string) int {
	r.t.Helper()
	evs, err := r.log.Range(r.ctx, sid, 1, 1<<40)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if in, err := event.Decode[event.Input](ev.Body); ev.Kind == event.KindInput && err == nil && in.DeliveryID == deliveryID {
			n++
		}
	}
	return n
}

func mustEvent(t *testing.T, kind event.Kind, author event.Author, body any) event.Event {
	t.Helper()
	ev, err := event.New(kind, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

type client struct {
	t     *testing.T
	ctx   context.Context
	conn  *acp.ClientSideConnection
	wire  net.Conn
	token string

	mu      sync.Mutex
	updates []acp.SessionNotification
	ends    []legionacp.TurnEnded
	rewinds map[string]int64
	changed chan struct{}
}

func newClient(t *testing.T, ctx context.Context, nc net.Conn) *client {
	c := &client{t: t, ctx: ctx, wire: nc, changed: make(chan struct{}, 1)}
	c.conn = acp.NewClientSideConnection(c, nc, nc)
	return c
}

func (c *client) initialize() acp.InitializeResponse {
	c.t.Helper()
	req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := req.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		c.t.Fatal(err)
	}
	return c.initializeWith(req)
}

func (c *client) initializePlain() acp.InitializeResponse {
	c.t.Helper()
	return c.initializeWith(acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
}

func (c *client) initializeWith(req acp.InitializeRequest) acp.InitializeResponse {
	c.t.Helper()
	resp, err := c.conn.Initialize(c.ctx, req)
	if err != nil {
		c.t.Fatal(err)
	}
	if c.token != "" {
		if err := c.authenticate(c.token); err != nil {
			c.t.Fatal(err)
		}
	}
	return resp
}

func (c *client) authenticate(token string) error {
	req := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
	if err := req.Meta.Set(legionacp.KeyToken, token); err != nil {
		return err
	}
	_, err := c.conn.Authenticate(c.ctx, req)
	return err
}

func (c *client) newSession() uuid.UUID {
	c.t.Helper()
	resp, err := c.conn.NewSession(c.ctx, acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}})
	if err != nil {
		c.t.Fatal(err)
	}
	return uuid.MustParse(string(resp.SessionId))
}

type prompt struct {
	done chan struct{}
	resp acp.PromptResponse
	err  error
}

func (c *client) prompt(sid uuid.UUID, text, deliveryID string) *prompt {
	p := &prompt{done: make(chan struct{})}
	req := acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock(text)}}
	if deliveryID != "" {
		if err := req.Meta.Set(legionacp.KeyDeliveryID, deliveryID); err != nil {
			c.t.Fatal(err)
		}
	}
	go func() {
		defer close(p.done)
		p.resp, p.err = c.conn.Prompt(c.ctx, req)
	}()
	return p
}

func (p *prompt) wait(t *testing.T) (acp.PromptResponse, legionacp.TurnEnded) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt got no answer")
	}
	if p.err != nil {
		t.Fatalf("prompt: %v", p.err)
	}
	var end legionacp.TurnEnded
	if err := p.resp.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || end.Turn == 0 {
		t.Fatalf("the prompt's answer has no Legion _meta of its turn's end (%v): %v", p.resp.Meta, err)
	}
	return p.resp, end
}

func (p *prompt) answered() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (c *client) texts(sid uuid.UUID, kind string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, n := range c.updates {
		if string(n.SessionId) != sid.String() {
			continue
		}
		var block *acp.ContentBlock
		switch {
		case kind == "agent" && n.Update.AgentMessageChunk != nil:
			block = &n.Update.AgentMessageChunk.Content
		case kind == "user" && n.Update.UserMessageChunk != nil:
			block = &n.Update.UserMessageChunk.Content
		case kind == "thought" && n.Update.AgentThoughtChunk != nil:
			block = &n.Update.AgentThoughtChunk.Content
		}
		if block != nil && block.Text != nil {
			out = append(out, block.Text.Text)
		}
	}
	return out
}

func (c *client) waitUntil(what string, ok func() bool) {
	c.t.Helper()
	deadline := time.After(10 * time.Second)
	for !ok() {
		select {
		case <-c.changed:
		case <-deadline:
			c.t.Fatalf("the client never got %s", what)
		}
	}
}

func (c *client) turnEnds() []legionacp.TurnEnded {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ends)
}

func (c *client) notifications() []acp.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.updates)
}

func (c *client) signal() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, n)
	c.mu.Unlock()
	c.signal()
	return nil
}

func (c *client) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method == "_dev.theorem.legion/rewound" {
		var n struct {
			SessionID string `json:"sessionId"`
			Seq       int64  `json:"seq"`
		}
		if err := json.Unmarshal(params, &n); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.rewinds == nil {
			c.rewinds = make(map[string]int64)
		}
		c.rewinds[n.SessionID] = n.Seq
		c.mu.Unlock()
		c.signal()
		return nil, nil
	}
	if method != legionacp.MethodTurnEnded {
		return nil, acp.NewMethodNotFound(method)
	}
	var end legionacp.TurnEnded
	if err := json.Unmarshal(params, &end); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.ends = append(c.ends, end)
	c.mu.Unlock()
	c.signal()
	return nil, nil
}

func (c *client) rewoundAt(sid uuid.UUID) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rewinds[sid.String()]
}

func (c *client) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (c *client) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (c *client) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (c *client) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (c *client) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (c *client) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (c *client) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}

func (c *client) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (c *client) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
}

func (c *client) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

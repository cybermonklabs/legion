package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
)

// client is an ACP client on the SDK's client side, connected to the harness's gateway over
// loopback TCP. It opts in to the Legion extensions and records what the gateway sends it.
type client struct {
	ctx  context.Context
	nc   net.Conn
	conn *acp.ClientSideConnection

	mu      sync.Mutex
	updates []acp.SessionNotification
	ends    []legionacp.TurnEnded
}

// connect authenticates as the owner used by the other harness tests.
func (r *rig) connect(ctx context.Context) (*client, error) {
	return r.connectAs(ctx, "owner")
}

func (r *rig) connectAs(ctx context.Context, name string) (*client, error) {
	token, ok := r.callerTokens[name]
	if !ok {
		return nil, fmt.Errorf("no gateway caller named %q", name)
	}
	nc, err := net.DialTimeout("tcp", r.gatewayAddr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	c := &client{ctx: ctx, nc: nc}
	c.conn = acp.NewClientSideConnection(c, nc, nc)
	c.conn.SetLogger(slog.New(slog.DiscardHandler))
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := init.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		nc.Close()
		return nil, err
	}
	if err := init.ClientCapabilities.Meta.Set(legionacp.AirMetaKey, legionacp.RewindCapability()); err != nil {
		nc.Close()
		return nil, err
	}
	if _, err := c.conn.Initialize(ctx, init); err != nil {
		nc.Close()
		return nil, fmt.Errorf("initialize: %w", err)
	}
	auth := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
	if err := auth.Meta.Set(legionacp.KeyToken, token); err != nil {
		nc.Close()
		return nil, err
	}
	if _, err := c.conn.Authenticate(ctx, auth); err != nil {
		nc.Close()
		return nil, fmt.Errorf("authenticate: %w", err)
	}
	return c, nil
}

func TestSplitGatewayReadsTheDriversDefinitionSource(t *testing.T) {
	r := newRig(t, apart)
	const body = "---\nname: worker\nmodel: mock/mock-model\n---\nDefinition source fixture.\n"
	path := r.file("agents/worker.md", body)
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	if end := c.prompt(sid, "e2e-definition-source", "").wait(t, time.Minute); end.Code != "done" {
		t.Fatalf("the turn ended %+v, want done", end)
	}
	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
	if err != nil {
		t.Fatal(err)
	}
	var state legionacp.StateResult
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	want := legionacp.DefinitionSource{Origin: path, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))}
	if state.AgentDefinition == nil || *state.AgentDefinition != want {
		t.Fatalf("the split gateway reported definition %+v, want %+v", state.AgentDefinition, want)
	}
}

// dial and dialAs close their connection when the test ends.
func (r *rig) dial() *client {
	return r.dialAs("owner")
}

func (r *rig) dialAs(name string) *client {
	r.t.Helper()
	c, err := r.connectAs(r.ctx, name)
	if err != nil {
		r.t.Fatalf("dial as %s: %v", name, err)
	}
	r.t.Cleanup(c.close)
	return c
}

func (c *client) close() { _ = c.nc.Close() }

// open opens a session of the worker agent whose workspace is dir on the harness's executor.
func (c *client) open(dir string, tools ...string) (uuid.UUID, error) {
	req := acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyAgent, "worker"); err != nil {
		return uuid.Nil, err
	}
	if len(tools) > 0 {
		if err := req.Meta.Set(legionacp.KeyTools, tools); err != nil {
			return uuid.Nil, err
		}
	}
	resp, err := c.conn.NewSession(c.ctx, req)
	if err != nil {
		return uuid.Nil, fmt.Errorf("session/new: %w", err)
	}
	return uuid.Parse(string(resp.SessionId))
}

// session opens a session on c whose workspace is the rig's work directory, and dumps its log
// if the test fails.
func (r *rig) session(c *client, tools ...string) uuid.UUID {
	r.t.Helper()
	sid, err := c.open(r.workDir, tools...)
	if err != nil {
		r.t.Fatal(err)
	}
	r.trackSession(sid)
	return sid
}

// load replays a session on this connection, from its newest checkpoint.
func (c *client) load(t *testing.T, sid uuid.UUID, dir string) legionacp.LoadResult {
	t.Helper()
	resp, err := c.conn.LoadSession(c.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatalf("session/load %s: %v", sid, err)
	}
	var res legionacp.LoadResult
	if err := resp.Meta.Get(legionacp.KeyLoad, &res); err != nil {
		t.Fatalf("session/load's answer holds no %s: %v", legionacp.KeyLoad, err)
	}
	return res
}

// pending is a session/prompt that runs in the background until its turn ends.
type pending struct {
	done chan struct{}
	resp acp.PromptResponse
	err  error
}

// prompt sends text to sid, with deliveryID when it is not empty.
func (c *client) prompt(sid uuid.UUID, text, deliveryID string) *pending {
	req := acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock(text)}}
	p := &pending{done: make(chan struct{})}
	if deliveryID != "" {
		if err := req.Meta.Set(legionacp.KeyDeliveryID, deliveryID); err != nil {
			p.err = err
			close(p.done)
			return p
		}
	}
	go func() {
		defer close(p.done)
		p.resp, p.err = c.conn.Prompt(c.ctx, req)
	}()
	return p
}

// end waits for the prompt's answer and answers the end of the turn that took it.
func (p *pending) end(bound time.Duration) (legionacp.TurnEnded, error) {
	select {
	case <-p.done:
	case <-time.After(bound):
		return legionacp.TurnEnded{}, fmt.Errorf("the prompt got no answer within %s", bound)
	}
	if p.err != nil {
		return legionacp.TurnEnded{}, fmt.Errorf("session/prompt: %w", p.err)
	}
	var end legionacp.TurnEnded
	if err := p.resp.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || end.Turn == 0 {
		return end, fmt.Errorf("the prompt's answer %v holds no end of its turn: %v", p.resp.Meta, err)
	}
	return end, nil
}

// wait is end for the test's goroutine.
func (p *pending) wait(t *testing.T, bound time.Duration) legionacp.TurnEnded {
	t.Helper()
	end, err := p.end(bound)
	if err != nil {
		t.Fatal(err)
	}
	return end
}

// submit commits an input with the Legion submit method, which answers at once.
func (c *client) submit(t *testing.T, sid uuid.UUID, text, deliveryID string) legionacp.SubmitResult {
	t.Helper()
	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock(text)}, DeliveryID: deliveryID,
	})
	if err != nil {
		t.Fatalf("%s: %v", legionacp.MethodSubmit, err)
	}
	var res legionacp.SubmitResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// toolUpdates is the status of each tool call update the client got about sid, by call id, in
// the order they came.
func (c *client) toolUpdates(sid uuid.UUID) map[string][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string][]string{}
	for _, n := range c.updates {
		if string(n.SessionId) != sid.String() {
			continue
		}
		switch {
		case n.Update.ToolCall != nil:
			id := string(n.Update.ToolCall.ToolCallId)
			out[id] = append(out[id], string(n.Update.ToolCall.Status))
		case n.Update.ToolCallUpdate != nil:
			if status, ok := n.Update.ToolCallUpdate.Status.Value(); ok {
				id := string(n.Update.ToolCallUpdate.ToolCallId)
				out[id] = append(out[id], string(status))
			}
		}
	}
	return out
}

// agentText is the agent message text the client got about sid.
func (c *client) agentText(sid uuid.UUID) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, n := range c.updates {
		if string(n.SessionId) == sid.String() && n.Update.AgentMessageChunk != nil && n.Update.AgentMessageChunk.Content.Text != nil {
			b.WriteString(n.Update.AgentMessageChunk.Content.Text.Text)
		}
	}
	return b.String()
}

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, n)
	c.mu.Unlock()
	return nil
}

func (c *client) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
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
	return nil, nil
}

// gotTurnEnded reports whether the client got the Legion turn_ended notification of sid's turn.
func (c *client) gotTurnEnded(sid uuid.UUID, turn int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, end := range c.ends {
		if end.SessionID == sid.String() && end.Turn == turn {
			return true
		}
	}
	return false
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

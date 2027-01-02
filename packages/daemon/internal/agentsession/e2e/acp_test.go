package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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

type client struct {
	ctx  context.Context
	nc   net.Conn
	conn *acp.ClientSideConnection

	mu      sync.Mutex
	updates []acp.SessionNotification
	ends    []legionacp.TurnEnded
}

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

func TestAgentSelectorsRefuseBeforeProviderCalls(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.file("agents/no-model.md", "---\nname: no-model\n---\nNot a runnable definition.\n")
		r.startAll()
		c := r.dial()
		for _, tc := range []struct {
			name       string
			agent      string
			definition string
			invalidNew bool
		}{
			{name: "unknown agent", agent: "not-installed"},
			{name: "malformed named definition", agent: "no-model"},
			{name: "malformed embedded definition", definition: "Missing YAML front matter.", invalidNew: true},
			{name: "conflicting selectors", agent: "worker", definition: "---\nname: worker\nmodel: mock/mock-model\n---\n", invalidNew: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
				if tc.agent != "" {
					if err := req.Meta.Set(legionacp.KeyAgent, tc.agent); err != nil {
						t.Fatal(err)
					}
				}
				if tc.definition != "" {
					if err := req.Meta.Set(legionacp.KeyAgentDefinition, legionacp.AgentDefinition{Name: "embedded", Body: tc.definition}); err != nil {
						t.Fatal(err)
					}
				}
				resp, err := c.conn.NewSession(c.ctx, req)
				if tc.invalidNew {
					var refused *acp.RequestError
					if !errors.As(err, &refused) || refused.Code != -32602 {
						t.Fatalf("session/new answered %v, want invalid params", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					sid := uuid.MustParse(string(resp.SessionId))
					_, err := c.prompt(sid, "e2e-definition-source", "").end(time.Minute)
					var refused *acp.RequestError
					if !errors.As(err, &refused) {
						t.Fatalf("session/prompt answered %v, want a definition refusal", err)
					}
				}
				if requests := r.model.requests(t); len(requests) != 0 {
					t.Fatalf("invalid selector sent %d provider requests, want none", len(requests))
				}
			})
		}
		sid := r.session(c)
		if end := c.prompt(sid, "e2e-definition-source", "").wait(t, time.Minute); end.Code != "done" {
			t.Fatalf("the valid definition ended %+v, want done", end)
		}
		if requests := r.model.requests(t); len(requests) != 1 {
			t.Fatalf("valid definition sent %d provider requests, want one", len(requests))
		}
	})
}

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

func (c *client) open(dir string) (uuid.UUID, error) {
	req := acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyAgent, "worker"); err != nil {
		return uuid.Nil, err
	}
	resp, err := c.conn.NewSession(c.ctx, req)
	if err != nil {
		return uuid.Nil, fmt.Errorf("session/new: %w", err)
	}
	return uuid.Parse(string(resp.SessionId))
}

func (r *rig) session(c *client) uuid.UUID {
	r.t.Helper()
	sid, err := c.open(r.workDir)
	if err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.sessions = append(r.sessions, sid)
	r.mu.Unlock()
	return sid
}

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

type pending struct {
	done chan struct{}
	resp acp.PromptResponse
	err  error
}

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

func (p *pending) wait(t *testing.T, bound time.Duration) legionacp.TurnEnded {
	t.Helper()
	end, err := p.end(bound)
	if err != nil {
		t.Fatal(err)
	}
	return end
}

func (p *pending) stopReason(t *testing.T) acp.StopReason {
	t.Helper()
	select {
	case <-p.done:
	default:
		t.Fatal("the prompt has no answer yet")
	}
	if p.err != nil {
		t.Fatalf("session/prompt: %v", p.err)
	}
	return p.resp.StopReason
}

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

package driver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func init() {
	registeredMCP = mcpPoints{windowHead: withMCPHead, plan: planMCP, run: runMCP}
}

func WithMCP(manager *mcpclient.Manager) Option {
	return func(d *Driver) { d.mcpManager = manager }
}

func (s *session) loadMCPServers() error {
	// ACP starts roots. Children and forks inherit those servers subject to their narrower tool lists.
	var err error
	s.clientServers, err = s.log().MCPServers(s.ctx(), s.head.Spec.Root)
	return err
}

func (s *session) addClientMCPServers() error {
	for _, srv := range s.clientServers {
		if slices.ContainsFunc(s.extensionServers, func(spec mcpclient.ServerSpec) bool { return spec.Name == srv.Name }) {
			return fmt.Errorf("client MCP server %q conflicts with a configured server", srv.Name)
		}
		s.extensionServers = append(s.extensionServers, srv)
	}
	return nil
}

func (s *session) serverPlacement(spec mcpclient.ServerSpec) event.Placement {
	if spec.Type == mcpclient.TypeHTTP || spec.Placement == hooks.PlacementDriver || s.workspace == nil {
		return event.PlacementDriver
	}
	return event.PlacementExecutor
}

func (s *session) mcpKey(spec mcpclient.ServerSpec) mcpclient.ConnKey {
	key := mcpclient.ConnKey{Server: spec.Name}
	if spec.Auth == mcpclient.AuthSession || spec.Source.Kind == mcpclient.SourceClient {
		key.Session = s.id
	}
	return key
}

func (s *session) listMCP() []mcpclient.ServerTools {
	var remote []mcpclient.ServerSpec
	out := make([]mcpclient.ServerTools, 0, len(s.extensionServers))
	for _, spec := range s.extensionServers {
		// A narrowed child may not even connect to a server it cannot call.
		if s.head.Spec.Parent != nil && !mcpServerSelected(s.bound, spec.Name, s.extensionServers) {
			continue
		}
		if s.serverPlacement(spec) == event.PlacementExecutor {
			remote = append(remote, spec)
			continue
		}
		spec.Placement = hooks.PlacementDriver
		key := s.mcpKey(spec)
		if s.probeMCP {
			key.Discovery = uuid.New()
		}
		listed := s.d.mcpManager.List(s.ctx(), key, spec)
		if s.probeMCP {
			if err := s.d.mcpManager.Close(key); err != nil {
				s.d.cfg.Logger.Warn("driver: close MCP discovery", "server", spec.Name, "error", err)
			}
		}
		out = append(out, listed)
	}
	if len(remote) == 0 {
		return out
	}
	ex, err := s.d.cfg.Executor(s.ctx(), s.workspace.ExecutorID)
	if err == nil {
		var listed []mcpclient.ServerTools
		listed, err = ex.ListTools(s.ctx(), executor.ListTools{Session: s.id, Epoch: s.lease.epoch,
			Workspace: s.workspace.Dir, Servers: remote, Probe: s.probeMCP})
		if err == nil {
			return append(out, listed...)
		}
	}
	for _, spec := range remote {
		out = append(out, mcpclient.ServerTools{ServerStatus: mcpclient.ServerStatus{Server: spec.Name, Placement: hooks.PlacementExecutor, Status: mcpclient.StatusUnavailable, Error: err.Error()}})
	}
	return out
}

// mcpServerSelected reports whether a narrowed child's selectors grant a tool of server. A name
// belongs to the configured server with the longest model-name prefix of it, so a grant of a__b's
// tools does not start a.
func mcpServerSelected(selectors []string, server string, servers []mcpclient.ServerSpec) bool {
	if selectors == nil {
		return true
	}
	return slices.ContainsFunc(selectors, func(n string) bool {
		owner, ok := mcpOwner(n, servers)
		return ok && owner == server
	})
}

// mcpOwner is the server of servers whose model-name prefix is the longest prefix of name.
func mcpOwner(name string, servers []mcpclient.ServerSpec) (string, bool) {
	owner, longest := "", 0
	for _, spec := range servers {
		if prefix := mcpclient.ModelName(spec.Name, ""); len(prefix) > longest && strings.HasPrefix(name, prefix) {
			owner, longest = spec.Name, len(prefix)
		}
	}
	return owner, longest > 0
}

func withMCPHead(s *session, head event.WindowHead, defined []string) event.WindowHead {
	if len(s.extensionServers) == 0 {
		return head
	}
	listed := s.listMCP()
	slices.SortFunc(listed, func(a, b mcpclient.ServerTools) int { return strings.Compare(a.Server, b.Server) })
	counts := map[string]int{}
	for _, srv := range listed {
		for _, t := range srv.Tools {
			counts[mcpclient.ModelName(srv.Server, t.Name)]++
		}
	}
	var dynamic []event.ToolSpec
	for _, srv := range listed {
		status := event.MCPServerStatus{Server: srv.Server, Placement: event.Placement(srv.Placement), Protocol: srv.Protocol, Status: srv.Status, Error: srv.Error}
		source := s.mcpServer(srv.Server)
		if source == nil {
			continue
		}
		if source.Source.Kind == mcpclient.SourceClient && status.Error != "" {
			status.Error = "the client-supplied server could not be reached or listed"
		}
		for _, t := range srv.Tools {
			name := mcpclient.ModelName(srv.Server, t.Name)
			_, builtin := s.d.tools.Lookup(name)
			switch {
			case len(name) > mcpclient.MaxModelName:
				status.Omitted = append(status.Omitted, fmt.Sprintf("%s: name longer than %d characters", t.Name, mcpclient.MaxModelName))
			case builtin || counts[name] > 1:
				status.Omitted = append(status.Omitted, fmt.Sprintf("%s: model name %s collides", t.Name, name))
			case tools.MCPAllowed(defined, srv.Server, name) && tools.MCPAllowed(s.bound, srv.Server, name):
				dynamic = append(dynamic, event.ToolSpec{Name: name, Description: t.Description, Schema: t.InputSchema, MCP: &event.MCPTool{Server: srv.Server, Tool: t.Name, Placement: status.Placement, Source: source.Source.Kind + ":" + source.Source.Name}})
			}
		}
		head.MCPServers = append(head.MCPServers, status)
	}
	slices.SortFunc(dynamic, func(a, b event.ToolSpec) int { return cmp.Compare(a.Name, b.Name) })
	head.Tools = append(head.Tools, dynamic...)
	reqctx.SetWindowHeadDigest(&head)
	return head
}

// withWindowMCP adds the MCP tools and server states the window's head listed when it opened, in
// their order there. It lists no server.
func withWindowMCP(s *session, head event.WindowHead, _ []string) event.WindowHead {
	cp := s.window.Checkpoint
	if len(s.extensionServers) == 0 || cp == nil || cp.WindowHead == nil {
		return head
	}
	for _, t := range cp.WindowHead.Tools {
		if t.MCP != nil {
			head.Tools = append(head.Tools, t)
		}
	}
	head.MCPServers = append(head.MCPServers, cp.WindowHead.MCPServers...)
	reqctx.SetWindowHeadDigest(&head)
	return head
}

func (s *session) mcpServer(name string) *mcpclient.ServerSpec {
	for i := range s.extensionServers {
		if s.extensionServers[i].Name == name {
			return &s.extensionServers[i]
		}
	}
	return nil
}

func (s *session) mcpTool(name string) *event.MCPTool {
	if !strings.HasPrefix(name, "mcp__") {
		return nil
	}
	if cp := s.window.Checkpoint; cp != nil && cp.WindowHead != nil {
		for _, t := range cp.WindowHead.Tools {
			if t.Name == name {
				return t.MCP
			}
		}
	}
	return nil
}

func (s *session) mcpAliases() map[string]string {
	var out map[string]string
	for _, name := range s.allowed {
		if t := s.mcpTool(name); t != nil {
			if out == nil {
				out = make(map[string]string)
			}
			out[name] = tools.MCPSelector(t.Server)
		}
	}
	return out
}

func planMCP(s *session, item event.Item) (event.ToolPlanned, bool) {
	t := s.mcpTool(item.Name)
	if t == nil || !slices.Contains(s.allowed, item.Name) {
		return event.ToolPlanned{}, false
	}
	args := json.RawMessage(item.Arguments)
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		return event.ToolPlanned{}, false
	}
	ends := slices.Contains(s.def.EndsTurn, item.Name) || slices.Contains(s.def.EndsTurn, tools.MCPSelector(t.Server))
	return event.ToolPlanned{CallID: item.CallID, Name: item.Name, Args: args, Placement: t.Placement, EndsTurn: ends}, true
}

func (s *session) checkChildMCPServers(def agentdef.Definition, names []string, namedTools bool) error {
	if !slices.ContainsFunc(names, func(name string) bool { return s.mcpTool(name) != nil }) {
		return nil
	}
	workspace := ""
	if s.workspace != nil {
		workspace = s.workspace.Dir
	}
	resolved, err := bundle.Resolve(def, false, s.d.cfg.Extensions, s.d.cfg.Bundles, workspace)
	if err != nil {
		return err
	}
	servers := append(resolved.MCPServers, s.clientServers...)
	for _, name := range names {
		// The parent's window names the server of each of its MCP tools.
		tool := s.mcpTool(name)
		if tool == nil {
			continue
		}
		i := slices.IndexFunc(servers, func(child mcpclient.ServerSpec) bool { return child.Name == tool.Server })
		if i < 0 {
			if namedTools {
				return fmt.Errorf("the child definition has no MCP server %q for tool %q", tool.Server, name)
			}
			continue
		}
		if parent := s.mcpServer(tool.Server); parent == nil || !mcpclient.SameServer(*parent, servers[i]) {
			return fmt.Errorf("the child definition would give %q a different MCP server (%q)", name, tool.Server)
		}
	}
	return nil
}

// The protocol needs a trace context even on a host with no telemetry exporter.
var localMCPTracer = sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())).Tracer("legion.harness.mcp")

func startMCPSpan(ctx context.Context) (context.Context, trace.Span, string) {
	spanCtx, span := otel.Tracer("legion.harness.mcp").Start(ctx, "MCP tools/call", trace.WithSpanKind(trace.SpanKindClient))
	if !span.SpanContext().IsValid() {
		span.End()
		spanCtx, span = localMCPTracer.Start(ctx, "MCP tools/call")
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(spanCtx, carrier)
	return spanCtx, span, carrier.Get(mcpclient.MetaTraceparent)
}

func runMCP(s *session, plan event.ToolPlanned) (bool, error) {
	t := s.mcpTool(plan.Name)
	if t == nil {
		return false, nil
	}
	spec := s.mcpServer(t.Server)
	if !slices.Contains(s.allowed, plan.Name) || spec == nil || s.serverPlacement(*spec) != plan.Placement || t.Placement != plan.Placement || t.Source != spec.Source.Kind+":"+spec.Source.Name {
		return true, s.refuseTool(plan, "MCP tool is no longer available in this workspace or configuration")
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(plan.Args, &args); err != nil || args == nil {
		return true, s.refuseTool(plan, "MCP tool arguments must be an object")
	}
	meta := mcpclient.Meta{Session: s.id, Root: s.head.Spec.Root, Parent: s.head.Spec.Parent, Subagent: s.head.Spec.Parent != nil, Agent: s.head.Spec.Agent, CallID: plan.CallID}
	spanCtx, span, traceparent := startMCPSpan(s.ctx())
	meta.Traceparent = traceparent
	if plan.Placement == event.PlacementExecutor {
		defer span.End()
		return true, s.runExecutorCommand(plan, executor.Run{Session: s.id, Epoch: s.lease.epoch, Call: plan.CallID, Name: plan.Name, Args: plan.Args, MCP: spec, MCPTool: t.Tool, Meta: &meta})
	}
	started, err := s.startDriverTool(plan)
	if err != nil || !started {
		span.End()
		return true, err
	}
	ctx, cancel := context.WithCancel(spanCtx)
	if s.mcpDone == nil {
		s.mcpDone = make(chan mcpCallResult)
		s.mcpCalls = make(map[core.CallID]context.CancelFunc)
	}
	s.mcpCalls[core.CallID(plan.CallID)] = cancel
	key, server, tool, done, leaseCtx := s.mcpKey(*spec), *spec, t.Tool, s.mcpDone, s.ctx()
	server.Placement = hooks.PlacementDriver
	go func() {
		defer span.End()
		defer cancel()
		out, callErr := s.d.mcpManager.Call(ctx, key, server, tool, plan.Args, meta)
		if server.Source.Kind == mcpclient.SourceClient && out.Result == nil && len(out.Raw) == 0 && callErr != nil {
			callErr = fmt.Errorf("the client-supplied MCP server %q gave no answer (%s)", server.Name, out.Status)
		}
		ev, chunks, err := executor.MCPResult(event.AuthorDriver, plan.CallID, out, callErr)
		select {
		case done <- mcpCallResult{core.CallID(plan.CallID), ev, chunks, err}:
		case <-leaseCtx.Done():
		}
	}()
	return true, nil
}

type mcpCallResult struct {
	call   core.CallID
	event  event.Event
	chunks [][]byte
	err    error
}

func (s *session) finishMCP(result mcpCallResult) error {
	delete(s.mcpCalls, result.call)
	if result.err != nil {
		return result.err
	}
	const batchSize = 16
	for off := 0; off < len(result.chunks); off += batchSize {
		if err := s.log().WriteChunks(s.ctx(), s.id, s.lease.epoch, string(result.call), off, result.chunks[off:min(off+batchSize, len(result.chunks))]); err != nil {
			return err
		}
	}
	return s.writeEvent(result.event)
}

package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestConfiguredExtensionsDoNotRunWithoutHandlers(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 10 * time.Second})
	r.agents["mcp"] = []byte("---\nmodel: fake/m1\nmcpServers: {remote: {type: http, url: 'https://example.test/mcp'}}\n---\nConfigured server.")
	r.agents["parent"] = []byte("---\nmodel: fake/m1\nhooks: {PreToolUse: [{matcher: Write, hooks: [{type: command, command: 'exit 2'}]}]}\n---\nStart the worker.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) != 0 || strings.Contains(req.userText(), "ended with code") {
			return say("done"), nil
		}
		if req.system == "Start the worker." {
			return calls(toolCall{"child", "task", `{"agent":"worker","task":"try the guarded command"}`}), nil
		}
		return calls(toolCall{"blocked", "bash", `{"command":"printf unexpectedly-ran"}`}), nil
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "worker.md")
	link := filepath.Join(dir, "alias.md")
	if err := os.WriteFile(file, []byte("---\nmodel: fake/m1\nhooks: {PreToolUse: [{matcher: Bash, hooks: [{type: command, command: 'exit 2'}]}]}\n---\nTry the command."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	r.start("driver", func(cfg *Config) {
		load := cfg.Agents
		cfg.Agents = func(name string) (agentdef.Definition, error) {
			if name == "worker" {
				return agentdef.Load(link)
			}
			return load(name)
		}
	}, func(d *Driver) { d.hooks, d.mcp = hookPoints{}, mcpPoints{} })

	mcp := r.session(sessionlog.SessionSpec{Agent: "mcp"})
	r.send(mcp, "mcp-start", "go")
	r.await(mcp, "the refused MCP session's turn to end", turnEnded(1))
	if len(r.model.seen()) != 0 {
		t.Fatal("the configured MCP session called a model without an MCP handler")
	}
	fault := r.await(mcp, "the startup refusal", kind(event.KindModelReply))
	if reply := decode[event.ModelReply](t, fault); reply.Fault == nil ||
		!strings.Contains(reply.Fault.Detail, "remote") || !strings.Contains(reply.Fault.Detail, "MCP handler") {
		t.Fatalf("configured MCP startup did not name its missing handler: %+v", reply.Fault)
	}

	parent := r.session(sessionlog.SessionSpec{Agent: "parent", Workspace: r.ws})
	r.send(parent, "start-child", "go")
	parentResult := r.await(parent, "the child to be created", kind(event.KindToolResult))
	childText := decode[event.ToolResult](t, parentResult).Result.Content[0].Text
	match := startedSubagent.FindStringSubmatch(childText)
	if match == nil {
		t.Fatalf("the parent did not start the deployment child: %s", childText)
	}
	child := uuid.MustParse(match[1])
	canonical, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	if spec := r.head(child).Spec; spec.AgentDigest == "" || spec.ClientDefinition || spec.AgentDefinitionPath != canonical {
		t.Fatalf("the child lost its trusted file provenance: %+v", spec)
	}
	task := decode[event.Input](t, r.await(child, "the parent task", kind(event.KindInput)))
	var inherited []hooks.Spec
	if err := json.Unmarshal(task.InheritedHooks, &inherited); err != nil || len(inherited) != 1 ||
		inherited[0].Matcher != "Write" || inherited[0].Event != hooks.PreToolUse {
		t.Fatalf("first child input lost the parent's Write hook: %+v (%v)", inherited, err)
	}
	end := decode[event.TurnEnded](t, r.await(child, "the guarded child's turn to end", turnEnded(1)))
	if end.Code != event.CodeDone {
		t.Fatalf("the pinned deployment child could not use its definition: %s", end.Code)
	}
	res := r.await(child, "the guarded call's refusal", kind(event.KindToolResult))
	if result := decode[event.ToolResult](t, res); result.Status != event.StatusError ||
		!strings.Contains(result.Result.Content[0].Text, "PreToolUse hook") ||
		!strings.Contains(result.Result.Content[0].Text, "no handler") {
		t.Fatalf("the pinned child lost its hook or bypassed the missing handler: %+v", result)
	}
	if slices.Contains(kinds(r.events(child)), event.KindToolStarted) {
		t.Fatal("the pinned child's tool started without its configured hook")
	}
}

func TestAmbiguousBuiltinArgumentsDoNotReachHooks(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 10 * time.Second})
	r.agent("guarded", "Run the tool.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) != 0 {
			return say("done"), nil
		}
		return calls(toolCall{"ambiguous", "bash", `{"command":"echo first","Command":"echo second"}`}), nil
	}
	var hookCalls atomic.Int32
	r.start("driver", nil, func(d *Driver) {
		d.hooks.beforeTool = func(_ *session, _ event.ToolPlanned) (bool, error) {
			hookCalls.Add(1)
			return false, nil
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "guarded", Workspace: r.ws})
	r.send(sid, "run", "go")
	res := decode[event.ToolResult](t, r.await(sid, "the ambiguous tool request to be refused", kind(event.KindToolResult)))
	if res.Status != event.StatusError || !strings.Contains(res.Result.Content[0].Text, `unknown field "Command"`) {
		t.Fatalf("ambiguous tool request returned %+v, want refusal for Command", res)
	}
	if hookCalls.Load() != 0 || slices.Contains(kinds(r.events(sid)), event.KindToolStarted) {
		t.Fatal("ambiguous tool request reached a hook or started a tool")
	}
}

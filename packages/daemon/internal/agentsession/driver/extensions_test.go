package driver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	body := []byte("---\nmodel: fake/m1\nhooks: {PreToolUse: [{matcher: Bash, hooks: [{type: command, command: 'exit 2'}]}]}\n---\nTry the command.")
	if err := os.WriteFile(file, body, 0o600); err != nil {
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
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	if h := r.head(child); h.Spec.HasClientDefinition() || h.Spec.AgentOrigin != canonical ||
		h.DefinitionDigest != digest || h.Spec.AgentDigest != digest {
		t.Fatalf("the child lost its trusted file provenance: %+v", h)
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

func writeHookRecoveryEvents(t *testing.T, r *rig, sid uuid.UUID, epoch int64, entries ...event.Event) []int64 {
	t.Helper()
	seqs, err := r.log.Write(testwait.Context(t), sid, epoch, entries...)
	if err != nil {
		t.Fatal(err)
	}
	return seqs
}

func acquireHookRecovery(t *testing.T, r *rig, sid uuid.UUID) int64 {
	t.Helper()
	epoch, err := r.log.Acquire(testwait.Context(t), sid, "previous")
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}

func releaseHookRecovery(t *testing.T, r *rig, sid uuid.UUID, epoch int64) {
	t.Helper()
	if err := r.log.Release(testwait.Context(t), sid, epoch); err != nil {
		t.Fatal(err)
	}
}

func hookRecoveryConfig(kind, matcher, command string) func(*Config) {
	return func(cfg *Config) {
		cfg.Extensions = bundle.Config{Hooks: map[string]any{kind: []any{map[string]any{
			"matcher": matcher,
			"hooks":   []any{map[string]any{"type": "command", "command": command}},
		}}}}
	}
}

func TestRecoveredStopDoesNotRunAfterAnOlderCheckpoint(t *testing.T) {
	r := newRig(t, rigOptions{lease: 5 * time.Second})
	r.agent("worker", "Answer.")
	sid := r.session(sessionlog.SessionSpec{Agent: "worker"})
	input := r.send(sid, "initial", "first question")
	epoch := acquireHookRecovery(t, r, sid)
	write := func(kind event.Kind, body any) int64 {
		return writeHookRecoveryEvents(t, r, sid, epoch, mustEvent(t, kind, event.AuthorDriver, body))[0]
	}
	write(event.KindTurnStarted, event.TurnStarted{Turn: 1, InputSeqs: []int64{input}})
	first := write(event.KindModelReply, event.ModelReply{Turn: 1, Step: 1, Items: []event.Item{event.Text(event.RoleAssistant, "first final")}})
	joined := r.send(sid, "joined", "one more question")
	write(event.KindHookRan, event.HookRan{HookID: "earlier-stop", Event: string(hooks.Stop), Turn: 1, TriggerSeq: first, Verdict: hooks.VerdictContinue})
	second := write(event.KindModelReply, event.ModelReply{Turn: 1, Step: 2, Items: []event.Item{event.Text(event.RoleAssistant, "second final")}})
	write(event.KindCheckpoint, event.Checkpoint{Method: event.MethodShake, CoversToSeq: first})
	write(event.KindModelReply, event.ModelReply{Turn: 1, Step: 3, Items: []event.Item{event.Text(event.RoleAssistant, "last final")}})
	write(event.KindCheckpoint, event.Checkpoint{Method: event.MethodShake, CoversToSeq: second,
		CoreState: core.EncodeState(core.State{Seq: second, Turn: 1, Step: 3, Phase: core.Running, Calling: true,
			Started: []int64{input}, Joined: []int64{joined}})})
	releaseHookRecovery(t, r, sid, epoch)

	r.start("recovered", hookRecoveryConfig("Stop", "", "exit 0"))
	r.await(sid, "the continued turn to end", turnEnded(1))
	var stops int
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindHookRan && decode[event.HookRan](t, ev).Event == string(hooks.Stop) {
			stops++
		}
	}
	if stops != 1 {
		t.Fatalf("Stop ran again after replaying the older checkpoint: %d facts, want 1", stops)
	}
}

func TestRecoveryAttachesCallStartedAfterAnUnhookedResult(t *testing.T) {
	r := newRig(t, rigOptions{lease: 5 * time.Second})
	ctx := testwait.Context(t)
	r.agent("worker", "Answer.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("done"), nil }
	sid := r.session(sessionlog.SessionSpec{Agent: "worker", Workspace: r.ws})
	input := r.send(sid, "initial", "run both calls")
	epoch := acquireHookRecovery(t, r, sid)
	const a, b = "finished", "still-live"
	action := json.RawMessage(`{"command":"while [ ! -f release ]; do sleep 0.02; done; printf actual-result"}`)
	writeHookRecoveryEvents(t, r, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{input}}),
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Items: []event.Item{
			{Type: event.ItemFunctionCall, Name: "write", CallID: a, Arguments: `{"path":"already-written","content":"old"}`},
			{Type: event.ItemFunctionCall, Name: "bash", CallID: b, Arguments: string(action)},
		}}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: a, Name: "write",
			Placement: event.PlacementExecutor, Args: json.RawMessage(`{"path":"already-written","content":"old"}`)}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: a, ExecutorID: r.ws.ExecutorID}),
	)
	if _, err := r.log.AppendResult(ctx, sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor,
		event.ToolResult{CallID: a, Status: event.StatusOK, Result: event.TextResult("already written", false)})); err != nil {
		t.Fatal(err)
	}
	writeHookRecoveryEvents(t, r, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: b, Name: "bash", Placement: event.PlacementExecutor, Args: action,
	}))
	release := func() {
		if err := os.WriteFile(filepath.Join(r.ws.Dir, "release"), nil, 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(release)
	if err := r.exec.Run(ctx, executor.Run{Session: sid, Epoch: epoch, Workdir: r.ws.Dir, Call: b, Name: "bash",
		Args: action, Deadline: time.Minute, Env: map[string]string{"PATH": "/usr/bin:/bin"}}); err != nil {
		t.Fatal(err)
	}
	releaseHookRecovery(t, r, sid, epoch)

	configure := hookRecoveryConfig("PostToolUse", "Write", "exit 0")
	recovered := make(chan core.Recovered, 1)
	r.start("recovered", func(cfg *Config) {
		configure(cfg)
		cfg.Stepped = func(_ uuid.UUID, _ core.State, ev core.Event) {
			if rec, ok := ev.(core.Recovered); ok {
				select {
				case recovered <- rec:
				default:
				}
			}
		}
	})
	select {
	case rec := <-recovered:
		if !slices.Contains(rec.Live, core.CallID(b)) {
			t.Fatalf("recovery lost the still-live call from its executor census: %+v", rec)
		}
	case <-ctx.Done():
		t.Fatal("no recovery answer before the deadline")
	}
	release()
	fact := r.await(sid, "the earlier result's PostToolUse hook", kind(event.KindHookRan))
	if h := decode[event.HookRan](t, fact); h.CallID != a {
		t.Fatalf("PostToolUse ran for %q, want %q", h.CallID, a)
	}
	res := r.await(sid, "the live call's real result", func(ev event.Event) bool {
		return ev.Kind == event.KindToolResult && decode[event.ToolResult](t, ev).CallID == b
	})
	if got := decode[event.ToolResult](t, res); got.Status != event.StatusOK ||
		!strings.Contains(got.Result.Content[0].Text, "actual-result") {
		t.Fatalf("recovery did not use the live call's real result: %+v", got)
	}
}

func TestRecoveryRefusesPlannedToolWhenTheAgentDefinitionIsMissing(t *testing.T) {
	r := newRig(t, rigOptions{lease: 5 * time.Second})
	sid := r.session(sessionlog.SessionSpec{Agent: "removed-agent", Workspace: r.ws})
	input := r.send(sid, "initial", "run a guarded command")
	epoch := acquireHookRecovery(t, r, sid)
	const args = `{"command":"touch bypassed"}`
	writeHookRecoveryEvents(t, r, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{input}}),
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Items: []event.Item{
			{Type: event.ItemFunctionCall, Name: "bash", CallID: "guarded", Arguments: args},
		}}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "guarded", Name: "bash",
			Placement: event.PlacementExecutor, Args: json.RawMessage(args)}),
	)
	releaseHookRecovery(t, r, sid, epoch)

	r.start("recovered", hookRecoveryConfig("PreToolUse", "Bash", "exit 2"))
	res := r.await(sid, "the guarded command's refusal", kind(event.KindToolResult))
	if got := decode[event.ToolResult](t, res); got.Status != event.StatusError ||
		!strings.Contains(got.Result.Content[0].Text, "removed-agent") {
		t.Fatalf("recovery did not refuse the command with the missing agent's name: %+v", got)
	}
	if slices.Contains(kinds(r.events(sid)), event.KindToolStarted) {
		t.Fatal("recovery started a command without loading its guard hooks")
	}
}

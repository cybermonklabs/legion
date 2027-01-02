package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBundleChildKeepsPinnedModelsAfterParentChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 10 * time.Second})
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".claude-plugin/plugin.json", `{"name":"roles"}`)
	write("agents/worker.md", "---\nname: worker\n---\nBundle worker.")
	write("lead.md", "---\nmodel: fake/m1\n---\nLead.")
	b, err := bundle.LoadBundle(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	childStarted := make(chan string, 1)
	var pause atomic.Bool
	pause.Store(true)
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "Bundle worker." {
			if pause.Load() {
				childStarted <- req.model
				<-ctx.Done()
				return agentloop.CallResult{}, ctx.Err()
			}
			return say("bundle child completed"), nil
		}
		if len(req.results()) != 0 || req.model == "m2" {
			return say("parent completed"), nil
		}
		return calls(toolCall{"create", "task", `{"agent":"roles:worker","task":"inspect the files"}`}), nil
	}
	configure := func(cfg *Config) {
		cfg.Agents = func(_ string) (agentdef.Definition, error) { return agentdef.Load(filepath.Join(dir, "lead.md")) }
		cfg.Bundles = []bundle.Bundle{b}
	}
	_, stop := r.start("first", configure)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead"})
	r.send(parent, "start", "start a child")
	res := decode[event.ToolResult](t, r.await(parent, "the bundle child to be created", kind(event.KindToolResult)))
	match := startedSubagent.FindStringSubmatch(res.Result.Content[0].Text)
	if match == nil {
		t.Fatalf("the call did not create the bundle child: %+v", res)
	}
	child := uuid.MustParse(match[1])
	if model := testwait.Receive(t, "the child to reach the first model", childStarted); model != "m1" {
		t.Fatalf("the child first selected %s, want m1", model)
	}
	stop()
	write("lead.md", "---\nmodel: fake/m2\n---\nLead.")
	parentDef, err := agentdef.Load(filepath.Join(dir, "lead.md"))
	if err != nil || len(parentDef.Models) != 1 || parentDef.Models[0] != "fake/m2" {
		t.Fatalf("changed parent definition: %+v, %v", parentDef.Models, err)
	}
	pause.Store(false)
	r.start("replacement", configure)
	ev := r.await(child, "the replacement driver's model reply", kind(event.KindModelReply))
	reply := decode[event.ModelReply](t, ev)
	if reply.Fault != nil || reply.Model != "m1" {
		t.Fatalf("the restarted child used model %q with fault %+v; want pinned m1, not the changed parent m2", reply.Model, reply.Fault)
	}
}

func TestUnreadableDefinitionDoesNotResolveBundleHooks(t *testing.T) {
	t.Parallel()
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	b := bundle.Bundle{Name: "guard", Hooks: []hooks.Spec{{ID: "workspace-guard", Event: hooks.PreToolUse}}}
	d := &Driver{tools: registry, cfg: Config{
		Bundles: []bundle.Bundle{b},
		Agents: func(string) (agentdef.Definition, error) {
			return agentdef.Definition{}, errors.New("definition could not be read")
		},
	}}
	s := session{d: d, head: sessionlog.Head{Spec: sessionlog.SessionSpec{Agent: "worker"}}}
	s.workspace = &event.WorkspaceRef{Dir: t.TempDir()}
	if err := s.resolveExtensions(); err != nil || len(s.extensionHooks) != 1 || s.extensionHooks[0].ID != "workspace-guard" {
		t.Fatalf("control: unrestricted bundle selection did not resolve the guard: %v, %v", s.extensionHooks, err)
	}
	s.setup()
	if s.setupErr == nil {
		t.Fatal("control: missing definition did not fail setup")
	}
	if err := s.resolveExtensions(); err != nil {
		t.Fatal(err)
	}
	if len(s.extensionHooks) != 0 {
		t.Fatalf("unreadable definition acquired bundle hooks after a workspace change: %v", s.extensionHooks)
	}
}

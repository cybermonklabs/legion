package tmux

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// orderedStarts holds what the daemon ordered of the launchers of a runtime whose tmux is a fake.
type orderedStarts struct {
	mu     sync.Mutex
	starts []shimwire.LauncherStart
}

func (o *orderedStarts) last() (shimwire.LauncherStart, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.starts) == 0 {
		return shimwire.LauncherStart{}, false
	}
	return o.starts[len(o.starts)-1], true
}

// servedLauncher connects the launcher of a pane that no process runs in, and that answers each start with yes.
type servedLauncher struct {
	Launcher
	serve func(runtime.SpawnSpec)
}

func (l servedLauncher) agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error) {
	l.serve(spec)
	if runner, ok := l.Launcher.(agentRunner); ok {
		return runner.agentRun(spec, host, run)
	}
	return shimwire.LauncherStart{Generation: spec.Generation, Argv: []string{shimwire.AgentProgramCodex}, Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramCodex, Directory: run.workDir}}, nil
}

func serveFakePanes(t *testing.T, r *Runtime) *orderedStarts {
	t.Helper()
	orders := &orderedStarts{}
	if r.paneLaunchers.AgentRuns == nil {
		r.paneLaunchers.AgentRuns = &paneRuns{ordered: map[claim.Token]string{}, told: map[claim.Token]shimwire.LauncherChild{}}
	}
	served := map[runtime.Backend]Launcher{}
	for backend, launcher := range r.launchers {
		served[backend] = servedLauncher{Launcher: launcher, serve: func(spec runtime.SpawnSpec) { orders.serve(t, r, spec) }}
	}
	r.launchers = served
	return orders
}

func (o *orderedStarts) serve(t *testing.T, r *Runtime, spec runtime.SpawnSpec) {
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	issue, _ := spec.Claim.Issue()
	loc := runtime.Locator{Claim: spec.Claim, Tmux: &runtime.TmuxLocator{Generation: spec.Generation}}
	session := r.paneLaunchers.Accept(spec.Claim, issue, time.Time{}, shimwire.LauncherHello{
		LauncherID: "test-" + string(spec.Claim), PodUID: loc.LauncherID(), ResumesBySession: true, ReadsWorkspace: true, NestedFiles: true,
		TaskWorktrees: true, CredentialWait: true, SendsReports: true, DispatchTaskStart: true, EnvoyProgram: true,
		AgentPrograms: []string{shimwire.AgentProgramClaudeCode, shimwire.AgentProgramCodex, shimwire.AgentProgramOhMyPi},
	})
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	go func() {
		writer, lines := shimwire.NewWriter(client), bufio.NewReader(client)
		_ = writer.WriteFrame(shimwire.LauncherState{})
		for {
			line, err := lines.ReadBytes('\n')
			if err != nil {
				return
			}
			var start shimwire.LauncherStart
			if !strings.Contains(string(line), `"type":"launcher_start"`) || json.Unmarshal(line, &start) != nil {
				continue
			}
			o.mu.Lock()
			o.starts = append(o.starts, start)
			o.mu.Unlock()
			_ = writer.WriteFrame(shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation})
			_ = writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: start.Generation, PID: 42}})
		}
	}()
}

func (f *fakeServerRuntime) lastOrder(t *testing.T) shimwire.LauncherStart {
	t.Helper()
	start, ok := f.orders.last()
	if !ok || start.Agent == nil {
		t.Fatal("the launcher of no pane was ordered to start an agent")
	}
	return start
}

func resumedConversation(f *fakeServerRuntime) string {
	start, ok := f.orders.last()
	if !ok || start.Agent == nil {
		return ""
	}
	return start.Agent.Conversation
}

func conversationOf(file string) string {
	_, id, _ := strings.Cut(strings.TrimSuffix(filepath.Base(file), ".jsonl"), "_")
	return id
}

func checkOrderedRoleText(t *testing.T, start shimwire.LauncherStart, text string) {
	t.Helper()
	path := start.Agent.RoleTextFile
	if !filepath.IsAbs(path) {
		t.Fatalf("the order names the text of the role %q, want an absolute path", path)
	}
	if got := readText(t, path); got != text {
		t.Errorf("the text of the role in %s holds %d bytes, want the whole %d-byte prompt byte for byte", path, len(got), len(text))
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

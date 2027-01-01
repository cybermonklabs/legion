package sandbox

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func agentOrderSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := childSpec(t)
	spec.Backend = runtime.BackendClaude
	spec.AgentProgram = shimwire.AgentProgramClaudeCode
	spec.Model = "the-model"
	return spec
}

func TestTheStartOfARunOfTheNewWayOrdersTheAdapterAndNamesItsProgram(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	const keyCommand = "cat /etc/model-key"
	spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = keyCommand
	l := launchOf(t, r, spec)
	start := launcherCommand(l, r)
	if start.Agent == nil {
		t.Fatal("the start of a run of the new way carries no agent order")
	}
	slot, _ := spec.Claim.Slot()
	order := *start.Agent
	for _, tc := range []struct {
		name      string
		got, want string
	}{
		{name: "program", got: order.Program, want: shimwire.AgentProgramClaudeCode},
		{name: "issue", got: order.Issue, want: spec.Issue},
		{name: "role", got: order.Role, want: string(spec.Role)},
		{name: "role type", got: order.RoleType, want: string(spec.Role)},
		{name: "directory", got: order.Directory, want: l.workspace},
		{name: "executable", got: order.Executable, want: rolestart.ClaudeCodeBinary(launcher.RoleStateHome(string(slot)), spec.Generation)},
		{name: "model", got: order.Model, want: spec.Model},
		{name: "role text file", got: order.RoleTextFile, want: systemPromptPath(spec.Generation)},
		{name: "skill installer", got: order.SkillInstaller, want: skillInstaller},
		{name: "conversation", got: order.Conversation, want: ""},
	} {
		if tc.got != tc.want {
			t.Errorf("the order's %s is %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	pointer := startEnv(start)[runtime.ClaudeModelKeyCommandFileVariable]
	if want := generationDir(spec.Generation) + "/" + runtime.ClaudeModelKeyCommandSecret; pointer != want || start.Files[runtime.ClaudeModelKeyCommandSecret] != keyCommand {
		t.Errorf("the start names the model key command at %q with the text %q, want %q with %q", pointer, start.Files[runtime.ClaudeModelKeyCommandSecret], want, keyCommand)
	}
	if !slices.Equal(order.PluginDirs, []string{claudePluginDir}) {
		t.Errorf("the order names the plugin directories %q, want %q", order.PluginDirs, []string{claudePluginDir})
	}
	if order.NewTries != 6 {
		t.Errorf("the order allows %d new tries after a model error, want 6", order.NewTries)
	}
	if len(order.ToolServers) != 1 || order.ToolServers[0].Name != claudelaunch.MCPServer ||
		order.ToolServers[0].Command == "" || len(order.ToolServers[0].Args) == 0 {
		t.Errorf("the order names the tool servers %+v, want the one server %s of the MCP document", order.ToolServers, claudelaunch.MCPServer)
	}
	if order.ProviderEnvDir != "" && !r.mountsProviders() {
		t.Errorf("a pod that mounts no provider keys is told the provider directory %q", order.ProviderEnvDir)
	}
	if err := start.Validate(); err != nil {
		t.Fatalf("the built-in implementer's start order was refused: %v", err)
	}
}

func TestTheStartOfARunOfTheNewWayRunsTheAdapterWithNoShimAndNoResume(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	spec.ResumeSessionFile = claudeTranscript(claim.RoleImplementer)
	start := launcherCommand(launchOf(t, r, spec), r)
	if start.ResumeFile != "" || start.ResumeSession != "" || start.AgentExecutable != "" {
		t.Errorf("the start of a run of the new way resumes %q/%q and names the executable %q, want none of the three",
			start.ResumeFile, start.ResumeSession, start.AgentExecutable)
	}
	if slices.Contains(start.Argv, "worker-shim") {
		t.Errorf("the argv of a run of the new way starts a worker shim: %q", start.Argv)
	}
	if got := start.Argv[len(start.Argv)-len(agentAdapterArgv):]; !slices.Equal(got, agentAdapterArgv) {
		t.Errorf("the argv ends with %q, want the adapter %q", got, agentAdapterArgv)
	}
	for _, word := range start.Argv {
		if strings.Contains(word, "--prompt-file") || strings.Contains(word, "--model") {
			t.Errorf("the argv carries a flag of the claude command line: %q", start.Argv)
		}
	}
	if start.Files[runtime.SystemPromptFile] == "" {
		t.Error("the start carries no system prompt file for the role text the order names")
	}
}

func TestAStartOfTodaysWayCarriesNoAgentOrder(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
	}{
		{name: "a claude role the setting does not name", spec: claudeWorkerSpec},
		{name: "a claude role that resumes", spec: claudeResumeSpec},
		{name: "an oh my pi role", spec: workerSpec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := launcherCommand(launchOf(t, r, tc.spec(t)), r)
			if start.Agent != nil {
				t.Errorf("a start of today's way carries the agent order %+v", *start.Agent)
			}
			if len(start.Argv) < 2 || start.Argv[1] != "worker-shim" {
				t.Errorf("a start of today's way runs %q, want its worker shim", start.Argv)
			}
		})
	}
}

// The Lattice save hook's plugin, legion/lattice in the claude-envoy plugin, loads only for a Claude
// Code role of a pod whose workspace uses Lattice, in today's way and through the agent program's
// adapter. A pod with no Lattice block and a kept Git pod of an issue the block selects start no
// save hook.
func TestOnlyALatticePodsClaudeCodeRoleLoadsTheLatticeSaveHook(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(claudePluginDir, "legion", "lattice")
	for _, tc := range []struct {
		name    string
		spec    func(*testing.T) runtime.SpawnSpec
		adapter bool
	}{
		{name: "today's way", spec: claudeWorkerSpec},
		{name: "the agent program's adapter", spec: agentOrderSpec, adapter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			loads := func(l launch, r *Runtime) bool {
				start := launcherCommand(l, r)
				if tc.adapter {
					return start.Agent != nil && slices.Contains(start.Agent.PluginDirs, hook)
				}
				return slices.Contains(start.Argv, hook)
			}
			spec := tc.spec(t)
			off := sandboxRuntime(t, SandboxConfig{})
			if loads(launchOf(t, off, spec), off) {
				t.Errorf("a role of a project with no Lattice block loads the Lattice save hook %s", hook)
			}
			on := sandboxRuntime(t, SandboxConfig{Lattice: latticeFor(spec.Repository)})
			l := launchOf(t, on, spec)
			if l.lattice == nil {
				t.Fatalf("the Lattice block does not select %s, so this case proves nothing", spec.Issue)
			}
			if !loads(l, on) {
				t.Errorf("a role of a Lattice pod does not load the Lattice save hook %s", hook)
			}
			l.kept = &keptPod{}
			if loads(l, on) {
				t.Errorf("a role started in a kept Git pod of an issue the Lattice block selects loads the Lattice save hook %s", hook)
			}
		})
	}
}

func TestAPodThatMountsProviderKeysTellsTheirDirectoryInTheOrder(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.ProviderKeys = map[string]string{"ANTHROPIC_API_KEY": "anthropic-key"}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !r.mountsProviders() {
		t.Fatal("the runtime of a deployment with provider keys mounts none")
	}
	start := launcherCommand(launchOf(t, r, agentOrderSpec(t)), r)
	if start.Agent == nil || start.Agent.ProviderEnvDir != ProvidersDir {
		t.Fatalf("the order names the provider directory %+v, want %s", start.Agent, ProvidersDir)
	}
}

func TestAnOrderOfTheNewWayIsRefusedForEachRoleButTheImplementer(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []runtime.SpawnSpec{claudeWorkerSpec(t), rootSpec(t)} {
		spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "the "+string(spec.Role)+" ") {
			t.Errorf("an order of the new way for the %s = %v, want a refusal that names the role", spec.Role, err)
		}
	}
	if _, err := r.prepare(agentOrderSpec(t)); err != nil {
		t.Errorf("an order of the new way for the implementer = %v, want none", err)
	}
}

func TestAnAgentConversationResumesExactlyTheRecordedClaudeSession(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, resume := range []bool{false, true} {
		t.Run(map[bool]string{false: "new session", true: "recorded session"}[resume], func(t *testing.T) {
			spec := agentOrderSpec(t)
			want := ""
			if resume {
				spec.ResumeSessionFile = claudeTranscript(claim.RoleImplementer)
				want = claudeTranscriptID
			}
			start := launcherCommand(launchOf(t, r, spec), r)
			if start.Agent == nil || start.Agent.Conversation != want {
				t.Fatalf("agent order = %+v, want conversation %q", start.Agent, want)
			}
		})
	}
}

func TestAnUnknownAgentConversationUsesTheMissingSessionRestart(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	spec.Generation = 2
	spec.ResumeSessionFile = claudeTranscript(claim.RoleImplementer)
	session := r.launchers.Accept(spec.Claim, spec.Issue, time.Time{},
		shimwire.LauncherHello{PodUID: "pod-1", LauncherID: "launcher-1", AgentPrograms: []string{shimwire.AgentProgramClaudeCode}})
	launcher, _ := serveLauncherPipe(t, session)
	sendFrame(t, launcher, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: shimwire.LauncherExitConversationUnknown}})
	if _, err := r.launchers.Await(t.Context(), spec.Claim, "pod-1"); err != nil {
		t.Fatal(err)
	}
	prev := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation("pod-1", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", PodUID: "pod-1", Generation: 1, Name: "old-pod", Container: "roles"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = r.Resume(ctx, &prev, spec)
	if !errors.Is(err, runtime.ErrSessionFileMissing) {
		t.Fatalf("resume after an unknown conversation = %v, want ErrSessionFileMissing so supervision starts a new session", err)
	}
}

func TestAnUnsupportedAgentProgramIsRefusedBeforeTaskConfirmation(t *testing.T) {
	t.Parallel()
	for _, agent := range []bool{true, false} {
		name := "the new way refuses before confirming"
		if !agent {
			name = "the old way still confirms"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := agentOrderSpec(t)
			if !agent {
				spec.AgentProgram = ""
			}
			g.launcher(spec.Claim)
			var confirmed bool
			refused := errors.New("the task confirmation refused")
			spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
				confirmed = true
				return refused
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if agent {
				if confirmed || err == nil || !strings.Contains(err.Error(), shimwire.AgentProgramClaudeCode) {
					t.Fatalf("unsupported program: confirmed %t, error %v; want refusal before confirmation", confirmed, err)
				}
			} else if !confirmed || !errors.Is(err, refused) {
				t.Fatalf("legacy start: confirmed %t, error %v; want the confirmation refusal", confirmed, err)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != "" {
				t.Fatalf("a refused start sent commands %q", commands)
			}
		})
	}
}

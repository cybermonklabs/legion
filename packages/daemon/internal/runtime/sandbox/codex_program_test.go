package sandbox

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const codexConversation = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"

func codexByLauncher(opts *Options) {
	dispatchBroker(testTransitionToken)(opts)
	opts.EnvoyURL, opts.NATSURLs = "http://envoy.internal.example", []string{"nats://hub.internal.example:4222"}
	opts.Pod.Env = map[string]string{"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "openai/codex-example:high",
		"NATS_AUTH": "broker"}
}

func codexAgentSpec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	var spec runtime.SpawnSpec
	if role == claim.RoleController {
		spec = controllerSpec(t)
	} else {
		token, err := claim.NewToken("legion", testTree, role)
		if err != nil {
			t.Fatal(err)
		}
		spec = testSpec(t, token, role, testTree)
	}
	spec.Backend, spec.AgentProgram = runtime.BackendCodex, shimwire.AgentProgramCodex
	spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = "print-the-key"
	return spec
}

func TestEachRoleRunsCodexInAPodWithoutAKeptVolume(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	codexByLauncher(&opts)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range claim.RolesByCommand {
		spec := codexAgentSpec(t, role)
		l := launchOf(t, r, spec)
		l.envoyProgram = true
		start := launcherCommand(l, r)
		if err := start.Validate(); err != nil {
			t.Fatalf("the order of the %s: %v", role, err)
		}
		order := start.Agent
		if order.Program != shimwire.AgentProgramCodex || order.Role != string(role) || order.Executable != codexInstall.Binary ||
			order.Model != "codex-example" || order.Effort != "high" || order.RoleTextFile != systemPromptPath(spec.Generation) || order.Conversation != "" {
			t.Errorf("the order of the %s is %+v", role, order)
		}
		if got, want := *order.ModelGateway, (shimwire.LauncherModelGateway{URL: "https://models.example/v1",
			CommandFile: generationDir(spec.Generation) + "/" + runtime.ClaudeModelKeyCommandSecret}); got != want {
			t.Errorf("the %s reaches its model at %+v, want %+v", role, got, want)
		}
		if start.Files[runtime.ClaudeModelKeyCommandSecret] != "print-the-key" {
			t.Errorf("the start of the %s has no file with the command of its key", role)
		}
		if len(order.ToolServers) != 1 || order.ToolServers[0].Name != "envoy" || !slices.Contains(order.ToolServers[0].Args, "codex") || len(order.PluginDirs) != 0 {
			t.Errorf("the %s has the tool servers %+v and the plugins %q, want Envoy's server for Codex alone", role, order.ToolServers, order.PluginDirs)
		}
		if got := start.Argv[len(start.Argv)-1]; !strings.Contains(got, "/codex-acp/") || slices.Contains(start.Argv, "codex-bridge") {
			t.Errorf("the %s runs %q, want the adapter of Codex", role, start.Argv)
		}
		if len(order.Beside) != 1 || order.Beside[0][0] != launcher.EnvoyProgram {
			t.Errorf("beside the %s run %q, want Envoy's program: nothing else brings Codex its messages", role, order.Beside)
		}
		env := startEnv(start)
		if env[ompsessions.StorageVariable] != ompsessions.SQLStorage || env[ompsessions.DSNFileVariable] == "" {
			t.Errorf("the launcher of the %s does not learn where to save the conversation", role)
		}
		for name := range maps.Keys(env) {
			if runtime.ReplacedByCodex(name) || slices.Contains(runtime.CodexRuntimeVariables, name) {
				t.Errorf("the start of the %s has %s, which belongs to the daemon's own bridge to Codex", role, name)
			}
		}
	}
}

func TestCodexGoesOnWithTheConversationOfItsClaim(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	codexByLauncher(&opts)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := codexAgentSpec(t, claim.RoleReviewer)
	spec.Generation, spec.ResumeSession, spec.CodexHomeGeneration = 3, codexConversation, 1
	start := launcherCommand(launchOf(t, r, spec), r)
	if start.Agent.Conversation != codexConversation || start.ResumeSession != "" || start.ResumeFile != "" {
		t.Fatalf("the order goes on with %q, and the start with %q and %q; want the order alone to name %s",
			start.Agent.Conversation, start.ResumeSession, start.ResumeFile, codexConversation)
	}
}

func TestCodexTakesItsKeyFromTheProjectedTokenWithoutACommand(t *testing.T) {
	t.Parallel()
	for _, projected := range []bool{true, false} {
		opts := goldenOptions()
		if projected {
			codexSandboxOptions(&opts)
		}
		volumes, mounts := opts.Pod.Volumes, opts.Pod.VolumeMounts
		opts = goldenOptions()
		codexByLauncher(&opts)
		opts.Pod.Volumes, opts.Pod.VolumeMounts = volumes, mounts
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		spec := codexAgentSpec(t, claim.RoleTester)
		delete(spec.Secrets, runtime.ClaudeModelKeyCommandSecret)
		l, err := r.prepare(spec)
		if !projected {
			if err == nil || !strings.Contains(err.Error(), runtime.CodexPodTokenFile) {
				t.Errorf("Codex without any key = %v, want a refusal that names %s", err, runtime.CodexPodTokenFile)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if gateway := launcherCommand(l, r).Agent.ModelGateway; gateway.TokenFile != runtime.CodexPodTokenFile || gateway.CommandFile != "" {
			t.Errorf("Codex takes its key from %+v, want the projected token", gateway)
		}
	}
}

func TestCodexStartsOnlyWhereEnvoysProgramBringsItsMessages(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ able, native bool }{
		"a launcher that runs Envoy's program":                                      {able: true},
		"a launcher that runs Envoy's program, with the servers of the native path": {able: true, native: true},
		"a launcher that does not":                                                  {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, func(g *rig, opts *Options) {
				g.agentPrograms, g.envoyProgram = []string{shimwire.AgentProgramCodex}, tc.able
				codexByLauncher(opts)
				if tc.native {
					opts.NativeNATSURLs = []string{"wss://native.internal.example"}
				}
			})
			g.r.launchers.AgentRuns = orderedTaskAgentRuns{}
			spec := codexAgentSpec(t, claim.RolePlanner)
			g.launcher(spec.Claim)
			_, err := g.r.Spawn(g.ctx, spec)
			if tc.able {
				if starts := startsSent(g, spec.Claim, 0); err != nil || len(starts) != 1 || starts[0].Agent == nil {
					t.Fatalf("the spawn sent %#v and ended with %v, want one order of Codex", starts, err)
				}
				return
			}
			if !errors.Is(err, errCodexMessages) {
				t.Fatalf("the spawn = %v, want %v", err, errCodexMessages)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != "" {
				t.Errorf("a refused start sent commands %q", commands)
			}
		})
	}
}

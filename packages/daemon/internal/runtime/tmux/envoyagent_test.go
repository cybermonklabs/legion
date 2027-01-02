package tmux

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestAPaneWithItsOwnLoginRunsEnvoysProgramBesideItsAgent(t *testing.T) {
	t.Parallel()
	login := map[string]string{
		"ENVOY_URL": "https://envoy.example", "ENVOY_NATS_URL": "nats://hub.example:4222", "NATS_AUTH": "broker",
		cipherclient.BrokerURLVar: "https://secrets.example", cipherclient.IdentityVar: paneIdentityKind,
		paneRegistrarVar: "machine-a", cipherclient.KeyDirVar: "/state/secrets/launch-3",
	}
	without := func(name string) map[string]string {
		env := maps.Clone(login)
		delete(env, name)
		return env
	}
	with := func(name, value string) map[string]string {
		env := maps.Clone(login)
		env[name] = value
		return env
	}
	const omp, claude, codex = shimwire.AgentProgramOhMyPi, shimwire.AgentProgramClaudeCode, shimwire.AgentProgramCodex
	for _, tc := range []struct {
		name                       string
		program                    string
		role                       claim.Role
		env                        map[string]string
		envoyProgram, envoyCommand bool
		want                       []string
		refused                    bool
	}{
		{name: "Oh My Pi", program: omp, role: claim.RoleImplementer, env: login, envoyProgram: true,
			want: []string{"/opt/tools/envoy-agent", "-role", "c-1", "-title", "LEG-7 implementer"}},
		{name: "Codex, the controller", program: codex, role: claim.RoleController, env: login, envoyProgram: true,
			want: []string{"/opt/tools/envoy-agent", "-role", "c-1", "-title", "LEG-7 controller", "-every-event"}},
		{name: "Claude Code with the commands beside the program", program: claude, role: claim.RoleImplementer, env: login, envoyProgram: true, envoyCommand: true,
			want: []string{"/opt/tools/envoy-agent", "-role", "c-1", "-title", "LEG-7 implementer"}},
		{name: "Claude Code, the controller", program: claude, role: claim.RoleController, env: login, envoyProgram: true, envoyCommand: true,
			want: []string{"/opt/tools/envoy-agent", "-role", "c-1", "-title", "LEG-7 controller", "-every-event"}},
		{name: "Claude Code without the commands, whose plugin takes the messages", program: claude, role: claim.RoleImplementer, env: login, envoyProgram: true},
		{name: "Claude Code without a login of the pane", program: claude, role: claim.RoleImplementer, env: without(cipherclient.BrokerURLVar), envoyProgram: true, envoyCommand: true},
		{name: "Claude Code on the native path", program: claude, role: claim.RoleImplementer, env: with("ENVOY_NATIVE_NATS_URL", "nats://native.example:4222"), envoyProgram: true, envoyCommand: true},
		{name: "a launcher that cannot run the program", program: omp, role: claim.RoleImplementer, env: login},
		{name: "no registrar", program: omp, role: claim.RoleImplementer, env: without(paneRegistrarVar), envoyProgram: true, envoyCommand: true},
		{name: "no login of the pane", program: omp, role: claim.RoleImplementer, env: without(cipherclient.BrokerURLVar), envoyProgram: true, envoyCommand: true},
		{name: "a login of another kind", program: omp, role: claim.RoleImplementer, env: with(cipherclient.IdentityVar, "gce"), envoyProgram: true, envoyCommand: true},
		{name: "a hub without the broker's login", program: omp, role: claim.RoleImplementer, env: without("NATS_AUTH"), envoyProgram: true, envoyCommand: true},
		{name: "the native path", program: omp, role: claim.RoleImplementer, env: with("ENVOY_NATIVE_NATS_URL", "nats://native.example:4222"), envoyProgram: true, envoyCommand: true},
		{name: "no hub", program: omp, role: claim.RoleImplementer, env: without("ENVOY_NATS_URL"), envoyProgram: true, envoyCommand: true},
		{name: "Codex beside a launcher that cannot run the program", program: codex, role: claim.RoleImplementer, env: login, refused: true},
		{name: "Codex without a login of the pane", program: codex, role: claim.RoleImplementer, env: without(cipherclient.BrokerURLVar), envoyProgram: true, envoyCommand: true, refused: true},
		{name: "Codex at a hub without the broker's login", program: codex, role: claim.RoleImplementer, env: without("NATS_AUTH"), envoyProgram: true, envoyCommand: true, refused: true},
		{name: "no Envoy", program: omp, role: claim.RoleImplementer, env: without("ENVOY_URL"), envoyProgram: true, envoyCommand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &Runtime{legion: "/opt/tools/legion", paneEnv: map[string]string{"NATS_AUTH": tc.env["NATS_AUTH"]}}
			var pairs []string
			for _, name := range slices.Sorted(maps.Keys(tc.env)) {
				if name != "NATS_AUTH" {
					pairs = append(pairs, "-e", name+"="+tc.env[name])
				}
			}
			spec := runtime.SpawnSpec{Claim: "c-1", Issue: "LEG-7", Role: tc.role, AgentProgram: tc.program}
			order := paneOrder{start: shimwire.LauncherStart{Env: []string{"XDG_STATE_HOME=/state"},
				Agent: &shimwire.LauncherAgentOrder{Program: tc.program}}}
			order.envoyAgent = r.envoyAgent(spec, pairs)
			command, err := order.command(tc.envoyProgram, tc.envoyCommand)
			if tc.refused {
				if !errors.Is(err, errCodexMessages) {
					t.Errorf("the start of Codex without Envoy's program gives %v, want %v", err, errCodexMessages)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if len(command.Agent.Beside) != 0 || shimwire.EnvValue(command.Env, "ENVOY_INBOUND") != "" {
					t.Errorf("the start runs %q beside the agent with %q, want neither the program nor ENVOY_INBOUND", command.Agent.Beside, command.Env)
				}
				return
			}
			if len(command.Agent.Beside) != 1 || !slices.Equal(command.Agent.Beside[0], tc.want) {
				t.Errorf("the start runs %q beside the agent, want %q", command.Agent.Beside, tc.want)
			}
			if got := shimwire.EnvValue(command.Env, "ENVOY_INBOUND"); got != "off" {
				t.Errorf("the agent's own Envoy plugin has ENVOY_INBOUND=%q, want off, so that only the program delivers", got)
			}
			if len(order.start.Agent.Beside) != 0 || len(order.start.Env) != 1 {
				t.Error("the order of the pane changed, which a second start would then carry twice")
			}
		})
	}
}

func TestThePaneLooksForEnvoysProgramBesideTheFileThatLegionLinksTo(t *testing.T) {
	t.Parallel()
	target, link := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "legion"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(target, "legion"), filepath.Join(link, "legion")); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{legion: filepath.Join(link, "legion"), paneEnv: map[string]string{"NATS_AUTH": "broker"}}
	pairs := []string{
		"-e", "ENVOY_URL=https://envoy.example", "-e", "ENVOY_NATS_URL=nats://hub.example:4222",
		"-e", cipherclient.BrokerURLVar + "=https://secrets.example", "-e", cipherclient.IdentityVar + "=" + paneIdentityKind,
		"-e", paneRegistrarVar + "=machine-a",
	}
	spec := runtime.SpawnSpec{Claim: "c-1", Issue: "LEG-7", Role: claim.RoleImplementer, AgentProgram: shimwire.AgentProgramClaudeCode}
	got := r.envoyAgent(spec, pairs)
	if want := filepath.Join(dir, "envoy-agent"); len(got) == 0 || got[0] != want {
		t.Errorf("the pane runs %q beside the agent, want %s beside the file that legion links to, where the launcher looks too", got, want)
	}
}

func TestAClaudeCodePaneWithEnvoysProgramHasNoPluginOfEnvoys(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	prompt := filepath.Join(state, "role.md")
	if err := os.WriteFile(prompt, []byte("Do the work."), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
	plugin := filepath.Join(state, "claude-envoy")
	launcher := claudeLauncher{launch: ClaudeLaunch{Binary: "/bin/true", PluginDir: plugin, Bun: "/bin/true", Adapter: []string{"/bin/true"}, SkillInstaller: "/bin/true"}}
	start, err := launcher.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: prompt, workDir: state})
	if err != nil {
		t.Fatal(err)
	}
	order := paneOrder{start: start, envoyAgent: []string{"/opt/tools/envoy-agent", "-role", string(spec.Claim)}}
	servers := func(agent *shimwire.LauncherAgentOrder) []string {
		var names []string
		for _, server := range agent.ToolServers {
			names = append(names, server.Name)
		}
		return names
	}
	with, err := order.command(true, true)
	if err != nil {
		t.Fatal(err)
	}
	beside := with.Agent
	if len(beside.PluginDirs) != 0 || len(beside.ToolServers) != 0 || len(beside.Beside) != 1 {
		t.Errorf("Claude Code beside Envoy's program gets the plugins %q and the tool servers %q, and runs %q beside it; want no plugin, no tool server and the program",
			beside.PluginDirs, servers(beside), beside.Beside)
	}
	without, err := order.command(true, false)
	if err != nil {
		t.Fatal(err)
	}
	own := without.Agent
	if !slices.Equal(own.PluginDirs, []string{plugin}) || !slices.Equal(servers(own), []string{ClaudeMCPServer}) || len(own.Beside) != 0 {
		t.Errorf("Claude Code without the commands gets the plugins %q and the tool servers %q, and runs %q beside it; want its plugin %s and the tool server %s alone",
			own.PluginDirs, servers(own), own.Beside, plugin, ClaudeMCPServer)
	}
	if !slices.Equal(order.start.Agent.PluginDirs, []string{plugin}) || len(order.start.Agent.ToolServers) != 1 {
		t.Error("the order of the pane lost its plugin, which a later start without the program then lacks")
	}
}

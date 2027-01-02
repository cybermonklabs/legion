package tmux

import (
	"maps"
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
	for _, tc := range []struct {
		name    string
		program string
		role    claim.Role
		env     map[string]string
		hello   bool
		want    []string
	}{
		{name: "Oh My Pi", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: login, hello: true,
			want: []string{"/opt/tools/envoy-agent", "-role", "c-1", "-title", "LEG-7 implementer"}},
		{name: "Codex, the controller", program: shimwire.AgentProgramCodex, role: claim.RoleController, env: login, hello: true,
			want: []string{"/opt/tools/envoy-agent", "-role", "c-1", "-title", "LEG-7 controller", "-every-event"}},
		{name: "a launcher that cannot run the program", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: login},
		{name: "Claude Code, whose plugin still takes the messages", program: shimwire.AgentProgramClaudeCode, role: claim.RoleImplementer, env: login, hello: true},
		{name: "no registrar", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: without(paneRegistrarVar), hello: true},
		{name: "no login of the pane", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: without(cipherclient.BrokerURLVar), hello: true},
		{name: "a login of another kind", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: with(cipherclient.IdentityVar, "gce"), hello: true},
		{name: "a hub without the broker's login", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: without("NATS_AUTH"), hello: true},
		{name: "the native path", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: with("ENVOY_NATIVE_NATS_URL", "nats://native.example:4222"), hello: true},
		{name: "no hub", program: shimwire.AgentProgramOhMyPi, role: claim.RoleImplementer, env: without("ENVOY_NATS_URL"), hello: true},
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
			command := order.command(tc.hello)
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

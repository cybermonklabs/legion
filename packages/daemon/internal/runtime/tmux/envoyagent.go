package tmux

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type paneOrder struct {
	start      shimwire.LauncherStart
	envoyAgent []string
}

var errCodexMessages = errors.New("only Envoy's own program brings Codex its messages, and it cannot run here: it needs envoy-agent beside legion, " +
	"the pane's own login at the secrets broker (dispatch_token_broker), ENVOY_URL, ENVOY_NATS_URL and NATS_AUTH=broker in the pane's environment, and no ENVOY_NATIVE_NATS_URL")

func (r *Runtime) envoyAgent(spec runtime.SpawnSpec, pairs []string) []string {
	if !launcher.TakesEnvoyProgram(spec.AgentProgram, true, true) {
		return nil
	}
	env := maps.Clone(r.paneEnvironment())
	if env == nil {
		env = map[string]string{}
	}
	for i := 1; i < len(pairs); i += 2 {
		if name, value, ok := strings.Cut(pairs[i], "="); ok {
			env[name] = value
		}
	}
	for _, name := range []string{"ENVOY_URL", "ENVOY_NATS_URL", cipherclient.BrokerURLVar, paneRegistrarVar} {
		if env[name] == "" {
			return nil
		}
	}
	if env[cipherclient.IdentityVar] != paneIdentityKind || env["NATS_AUTH"] != "broker" || env["ENVOY_NATIVE_NATS_URL"] != "" {
		return nil
	}
	legion := r.legion
	if resolved, err := filepath.EvalSymlinks(legion); err == nil {
		legion = resolved
	}
	return launcher.EnvoyAgentCommand(filepath.Join(filepath.Dir(legion), launcher.EnvoyProgramFile), spec.Claim, spec.Issue, spec.Role)
}

func (o paneOrder) command(envoyProgram, envoyCommand bool) (shimwire.LauncherStart, error) {
	command := o.start
	if o.envoyAgent == nil || command.Agent == nil || !launcher.TakesEnvoyProgram(command.Agent.Program, envoyProgram, envoyCommand) {
		if command.Agent != nil && command.Agent.Program == shimwire.AgentProgramCodex {
			return shimwire.LauncherStart{}, errCodexMessages
		}
		return command, nil
	}
	agent := *command.Agent
	agent.Beside = append(slices.Clip(agent.Beside), o.envoyAgent)
	if agent.Program == shimwire.AgentProgramClaudeCode {
		agent.PluginDirs, agent.ToolServers = nil, nil
	}
	command.Agent, command.Env = &agent, append(slices.Clip(command.Env), "ENVOY_INBOUND=off")
	return command, nil
}

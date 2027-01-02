package tmux

import (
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

func (r *Runtime) envoyAgent(spec runtime.SpawnSpec, broker, pairs []string) []string {
	if spec.AgentProgram != shimwire.AgentProgramOhMyPi && spec.AgentProgram != shimwire.AgentProgramCodex {
		return nil
	}
	login := environValue(broker)
	if login(cipherclient.BrokerURLVar) == "" || login(cipherclient.IdentityVar) != paneIdentityKind || login(paneRegistrarVar) == "" {
		return nil
	}
	env := map[string]string{}
	maps.Copy(env, r.paneEnvironment())
	for i := 1; i < len(pairs); i += 2 {
		if name, value, ok := strings.Cut(pairs[i], "="); ok {
			env[name] = value
		}
	}
	if env["ENVOY_URL"] == "" || env["ENVOY_NATS_URL"] == "" || env["ENVOY_NATIVE_NATS_URL"] != "" || env["NATS_AUTH"] != "broker" {
		return nil
	}
	return launcher.EnvoyAgentCommand(filepath.Join(filepath.Dir(r.legion), launcher.EnvoyProgramFile), spec.Claim, spec.Issue, spec.Role)
}

func (o paneOrder) command(envoyProgram bool) shimwire.LauncherStart {
	command := o.start
	if o.envoyAgent == nil || !envoyProgram || command.Agent == nil {
		return command
	}
	agent := *command.Agent
	agent.Beside = append(slices.Clip(agent.Beside), o.envoyAgent)
	command.Agent, command.Env = &agent, append(slices.Clip(command.Env), "ENVOY_INBOUND=off")
	return command
}

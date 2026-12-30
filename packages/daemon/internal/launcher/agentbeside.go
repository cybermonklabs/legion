package launcher

import (
	"context"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	besideSettled = time.Minute
	besideLongest = 30 * time.Second
)

func besideStateOf(settings agentrun.Settings) string {
	return filepath.Join(filepath.Dir(settings.Journal), "beside")
}

func (m *manager) besideEnvironment(env []string, settings agentrun.Settings) []string {
	env = agentEnvironment(env)
	for name, value := range map[string]string{
		legionacp.SocketVariable:   settings.Clients,
		legionacp.StateVariable:    besideStateOf(settings),
		agentSecretsKeyDirVariable: roleKeyDirOf(m.cfg, m.role),
	} {
		env = append(shimwire.WithoutEnv(env, name), name+"="+value)
	}
	return env
}

func (m *manager) startBeside(ctx context.Context, command shimwire.LauncherStart, env []string, settings agentrun.Settings) {
	if settings.Clients == "" {
		m.logf("launcher: role %s: no other program can join this agent, and none starts beside it: this launcher has no --roles-dir, so the agent could open the socket and pass as a person", m.role)
		return
	}
	stdout, stderr := m.roleOutput()
	for _, argv := range command.Agent.Beside {
		go m.keepBeside(ctx, roleCommand{
			Argv: argv, Env: m.besideEnvironment(env, settings), Generation: command.Generation,
			Directory: command.Agent.Directory, Stdout: stdout, Stderr: stderr,
		})
	}
}

func (m *manager) keepBeside(ctx context.Context, command roleCommand) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hold, err := m.holdRoleCommand(command.Generation, cancel)
	if err != nil {
		return
	}
	defer m.releaseRoleCommand(hold)
	for failures := 0; ; {
		began := time.Now()
		err := m.runInGroup(ctx, command)
		if ctx.Err() != nil {
			return
		}
		if failures++; time.Since(began) > besideSettled {
			failures = 1
		}
		wait := min(backoff.Wait(time.Second, failures), besideLongest)
		m.logf("launcher: role %s: %s, which runs beside the agent, ended and starts again in %v: %v", m.role, command.Argv[0], wait, err)
		if backoff.Sleep(ctx, wait) != nil {
			return
		}
	}
}

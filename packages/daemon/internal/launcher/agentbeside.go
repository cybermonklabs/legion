package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	besideSettled = time.Minute
	besideLongest = 30 * time.Second
	besideLeaves  = 5 * time.Second

	askedFileVariable = "ENVOY_ASKED_FILE"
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

func withAskedFile(env []string) []string {
	env = shimwire.WithoutEnv(env, askedFileVariable)
	state := shimwire.EnvValue(env, "XDG_STATE_HOME")
	if state == "" {
		return env
	}
	beside := besideStateOf(agentrun.Settings{Journal: filepath.Join(state, agentJournalDir)})
	file := filepath.Join(beside, legionacp.AskedFile)
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return env
	}
	return append(env, askedFileVariable+"="+file)
}

func (m *manager) startBeside(life context.Context, command shimwire.LauncherStart, env []string, settings agentrun.Settings) (leave func(within time.Duration)) {
	if settings.Clients == "" {
		m.logf("launcher: role %s: no other program can join this agent, and none starts beside it: this launcher has no --roles-dir, so the agent could open the socket and pass as a person", m.role)
		return func(time.Duration) {}
	}
	programs, end := context.WithCancel(context.WithoutCancel(life))
	context.AfterFunc(life, func() { time.AfterFunc(agentEndBound-time.Second, end) })
	var running sync.WaitGroup
	stdout, stderr := m.roleOutput()
	for _, argv := range command.Agent.Beside {
		running.Go(func() {
			m.keepBeside(life, programs, roleCommand{
				Argv: argv, Env: m.besideEnvironment(env, settings), Generation: command.Generation,
				Directory: command.Agent.Directory, Stdout: stdout, Stderr: stderr,
			})
		})
	}
	return func(within time.Duration) {
		defer time.AfterFunc(within, end).Stop()
		running.Wait()
	}
}

func (m *manager) keepBeside(life, program context.Context, command roleCommand) {
	for failures := 0; life.Err() == nil; {
		began := time.Now()
		err := m.runInGroup(program, command)
		if life.Err() != nil {
			return
		}
		if failures++; time.Since(began) > besideSettled {
			failures = 1
		}
		wait := min(backoff.Wait(time.Second, failures), besideLongest)
		m.logf("launcher: role %s: %s, which runs beside the agent, ended and starts again in %v: %v", m.role, command.Argv[0], wait, err)
		if backoff.Sleep(life, wait) != nil {
			return
		}
	}
}

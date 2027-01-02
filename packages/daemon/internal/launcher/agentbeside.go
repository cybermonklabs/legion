package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	besideSettled    = time.Minute
	besideLongest    = 30 * time.Second
	besideLeaves     = 5 * time.Second
	besideDir        = "beside"
	besideSocketFile = "envoy.sock"
	besideSocketName = "ENVOY_AGENT_SOCKET"
)

// EnvoyProgramFile is the name of Envoy's own program. On a person's machine it stands beside the legion binary.
const EnvoyProgramFile = "envoy-agent"

// EnvoyProgram is Envoy's own program in the worker image. Beside an agent it delivers the agent's messages.
const EnvoyProgram = "/opt/legion/bin/" + EnvoyProgramFile

// BesideSocket is the socket on which Envoy's program beside an agent answers that agent, in the role's state home.
func BesideSocket(stateHome string) string {
	return filepath.Join(stateHome, filepath.Dir(agentJournalDir), besideDir, besideSocketFile)
}

// EnvoyAgentCommand is the command of Envoy's program beside the agent of a claim, whose file is program.
func EnvoyAgentCommand(program string, token claim.Token, issue string, role claim.Role) []string {
	command := []string{program, "-role", string(token), "-title", strings.TrimSpace(issue + " " + string(role))}
	if role == claim.RoleController {
		command = append(command, "-every-event")
	}
	return command
}

// TakesEnvoyProgram says whether an agent of program runs Envoy's own program beside it, by what the hello of its
// launcher says. Oh My Pi and Codex need envoyProgram. Claude Code needs envoyCommand: it then has no plugin of
// Envoy's and sends with the commands envoy and dispatch.
func TakesEnvoyProgram(program string, envoyProgram, envoyCommand bool) bool {
	switch program {
	case shimwire.AgentProgramOhMyPi, shimwire.AgentProgramCodex:
		return envoyProgram
	case shimwire.AgentProgramClaudeCode:
		return envoyCommand && false
	}
	return false
}

func (m *manager) paneBesideEnvironment(env []string, command shimwire.LauncherStart) []string {
	if !m.inPane() || len(command.Agent.Beside) == 0 {
		return env
	}
	env = append(shimwire.WithoutEnv(env, besideSocketName), besideSocketName+"="+filepath.Join(m.private, besideSocketFile))
	if m.cfg.EnvoyProgram == "" {
		return env
	}
	commands, path := filepath.Dir(m.cfg.EnvoyProgram), filepath.SplitList(shimwire.EnvValue(env, "PATH"))
	if slices.ContainsFunc(path, func(dir string) bool { return filepath.Clean(dir) == commands }) {
		return env
	}
	return append(shimwire.WithoutEnv(env, "PATH"), "PATH="+strings.Join(append(path, commands), string(filepath.ListSeparator)))
}

func (m *manager) envoyProgram() string {
	if m.inPane() {
		return m.cfg.EnvoyProgram
	}
	return cmp.Or(m.cfg.EnvoyProgram, EnvoyProgram)
}

func (m *manager) runsEnvoyProgram() bool {
	return isProgram(m.envoyProgram()) && m.clientsSocket() != ""
}

func (m *manager) hasEnvoyCommand() bool {
	commands := filepath.Dir(m.envoyProgram())
	return m.runsEnvoyProgram() && isProgram(filepath.Join(commands, "envoy")) && isProgram(filepath.Join(commands, "dispatch"))
}

func isProgram(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func besideStateOf(settings agentrun.Settings) string {
	return filepath.Join(filepath.Dir(settings.Journal), besideDir)
}

func (m *manager) besideEnvironment(env []string, settings agentrun.Settings) []string {
	env = agentEnvironment(env)
	names := map[string]string{
		legionacp.SocketVariable: settings.Clients,
		legionacp.StateVariable:  besideStateOf(settings),
	}
	if !m.inPane() {
		names[agentSecretsKeyDirVariable] = roleKeyDirOf(m.cfg, m.role)
	}
	for name, value := range names {
		env = append(shimwire.WithoutEnv(env, name), name+"="+value)
	}
	return env
}

type besidePrograms struct {
	m        *manager
	life     context.Context
	programs context.Context
	end      context.CancelFunc
	commands []roleCommand
	running  sync.WaitGroup
	joins    *joiners

	mu       sync.Mutex
	round    *besideRound
	over     bool
	released error
}

type joiners struct {
	mu        sync.Mutex
	processes map[int]string
}

func (j *joiners) start(cmd *exec.Cmd, start func(*exec.Cmd) (func(), error)) (func(), error) {
	if j == nil {
		return start(cmd)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	started, err := start(cmd)
	if err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	j.processes[pid], _ = registry.ProcessStart(pid)
	return func() {
		j.mu.Lock()
		delete(j.processes, pid)
		j.mu.Unlock()
		started()
	}, nil
}

func (b *besidePrograms) admit(conn net.Conn) error {
	pid, err := peerProcess(conn)
	if err != nil {
		return fmt.Errorf("the process of a connection to the agent's clients is not known, so it does not join: %w", err)
	}
	if b != nil {
		b.joins.mu.Lock()
		defer b.joins.mu.Unlock()
		if began, ok := b.joins.processes[pid]; ok {
			if now, err := registry.ProcessStart(pid); err == nil && began != "" && now == began {
				return nil
			}
			return fmt.Errorf("process %d has the number of a program that the launcher started beside the agent, but another start, so it does not join it", pid)
		}
	}
	return fmt.Errorf("process %d is no program that the launcher started beside the agent, so it does not join it", pid)
}

type besideRound struct {
	leave chan struct{}
	left  chan error
	kill  context.CancelFunc
}

func (m *manager) startBeside(life context.Context, command shimwire.LauncherStart, env []string, settings agentrun.Settings) *besidePrograms {
	if settings.Clients == "" {
		m.logf("launcher: role %s: no other program can join this agent, and none starts beside it: this launcher has no --roles-dir, so the agent could open the socket and pass as a person", m.role)
		return nil
	}
	b := &besidePrograms{m: m, life: life, joins: &joiners{processes: make(map[int]string)}}
	b.programs, b.end = context.WithCancel(context.WithoutCancel(life))
	context.AfterFunc(life, func() { time.AfterFunc(agentEndBound-time.Second, b.end) })
	stdout, stderr := m.roleOutput()
	for _, argv := range command.Agent.Beside {
		b.commands = append(b.commands, roleCommand{
			Argv: argv, Env: m.besideEnvironment(env, settings), Generation: command.Generation,
			Directory: command.Agent.Directory, Stdout: stdout, Stderr: stderr, Joins: b.joins,
		})
	}
	b.start()
	return b
}

func (b *besidePrograms) start() {
	ctx, kill := context.WithCancel(b.programs)
	round := &besideRound{leave: make(chan struct{}), left: make(chan error, len(b.commands)), kill: kill}
	for _, command := range b.commands {
		command.Leave = round.leave
		b.running.Go(func() { round.left <- b.m.keepBeside(b.life, ctx, command) })
	}
	b.round = round
}

func (b *besidePrograms) release(ctx context.Context) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.round == nil {
		return b.released
	}
	round := b.round
	b.round, b.released = nil, nil
	defer round.kill()
	defer context.AfterFunc(ctx, round.kill)()
	close(round.leave)
	for range b.commands {
		b.released = errors.Join(b.released, <-round.left)
	}
	if b.released == nil {
		b.released = b.life.Err()
	} else if err := ctx.Err(); err != nil {
		b.released = errors.Join(err, b.released)
	}
	return b.released
}

func (b *besidePrograms) resume() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.over || b.round != nil {
		return
	}
	for i := range b.commands {
		b.commands[i].Env = append(shimwire.WithoutEnv(b.commands[i].Env, legionacp.ResumedVariable), legionacp.ResumedVariable+"=1")
	}
	b.start()
}

func (b *besidePrograms) leave(within time.Duration) {
	if b == nil {
		return
	}
	defer time.AfterFunc(within, b.end).Stop()
	b.mu.Lock()
	b.over = true
	b.mu.Unlock()
	b.running.Wait()
}

func (m *manager) keepBeside(life, program context.Context, command roleCommand) error {
	for failures := 0; life.Err() == nil; {
		began := time.Now()
		err := m.runInGroup(program, command)
		select {
		case <-command.Leave:
			return err
		case <-life.Done():
			return life.Err()
		default:
		}
		if failures++; time.Since(began) > besideSettled {
			failures = 1
		}
		wait := min(backoff.Wait(time.Second, failures), besideLongest)
		m.logf("launcher: role %s: %s, which runs beside the agent, ended and starts again in %v: %v", m.role, command.Argv[0], wait, err)
		select {
		case <-command.Leave:
			return fmt.Errorf("%s does not run: %w", command.Argv[0], errors.Join(err, errBesideEnded))
		case <-life.Done():
		case <-time.After(wait):
		}
	}
	return life.Err()
}

var errBesideEnded = errors.New("it ended before it could give anything back")

package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

const (
	besideSettled = time.Minute
	besideLongest = 30 * time.Second
	besideLeaves  = 5 * time.Second
	besideDir     = "beside"

	besideSocketFile     = "envoy.sock"
	besideSocketVariable = "ENVOY_AGENT_SOCKET"
)

// EnvoyProgram is Envoy's own program in the worker image. Beside an agent it delivers the agent's messages.
const EnvoyProgram = "/opt/legion/bin/envoy-agent"

// BesideSocket is the socket that the daemon names to a launcher, which gives the agent and the program one of its own
// (agentSettings). A launcher of an earlier release uses this one, in the role's state home.
func BesideSocket(stateHome string) string {
	return filepath.Join(stateHome, filepath.Dir(agentJournalDir), besideDir, besideSocketFile)
}

func (m *manager) envoyProgram() string { return cmp.Or(m.cfg.EnvoyProgram, EnvoyProgram) }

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
	for name, value := range map[string]string{
		legionacp.SocketVariable:   settings.Clients,
		legionacp.StateVariable:    m.besideState(settings),
		besideSocketVariable:       filepath.Join(filepath.Dir(settings.Socket), besideSocketFile),
		agentSecretsKeyDirVariable: roleKeyDirOf(m.cfg, m.role),
	} {
		env = append(shimwire.WithoutEnv(env, name), name+"="+value)
	}
	return env
}

func (m *manager) besideState(settings agentrun.Settings) string {
	if m.role == string(claim.RoleController) {
		return besideStateOf(settings)
	}
	return filepath.Join(m.cfg.cover().roleTemp(m.role), besideDir)
}

func (m *manager) makeBesideState(settings agentrun.Settings, generation uint64) error {
	state, earlier := m.besideState(settings), besideStateOf(settings)
	_, missing := os.Lstat(state)
	if err := rolefile.MakeDirectories(state, 0o700); err != nil || state == earlier || generation == 1 || !errors.Is(missing, fs.ErrNotExist) {
		return err
	}
	if err := moveBesideState(earlier, state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.logf("launcher: role %s: what the programs beside the agent kept under an earlier release stays in %s, and they start without it: %v", m.role, earlier, err)
	}
	return nil
}

func moveBesideState(earlier, state string) error {
	from, earlierName, err := rolefile.Walk(earlier)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(from)
	to, stateName, err := rolefile.Walk(state)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(to)
	return unix.Renameat(from, earlierName, to, stateName)
}

type besidePrograms struct {
	m        *manager
	life     context.Context
	programs context.Context
	end      context.CancelFunc
	commands []roleCommand
	running  sync.WaitGroup

	mu       sync.Mutex
	round    *besideRound
	over     bool
	released error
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
	b := &besidePrograms{m: m, life: life}
	b.programs, b.end = context.WithCancel(context.WithoutCancel(life))
	context.AfterFunc(life, func() { time.AfterFunc(agentEndBound-time.Second, b.end) })
	stdout, stderr := m.roleOutput()
	for _, argv := range command.Agent.Beside {
		b.commands = append(b.commands, roleCommand{
			Argv: argv, Env: m.besideEnvironment(env, settings), Generation: command.Generation,
			Directory: command.Agent.Directory, Stdout: stdout, Stderr: stderr,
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

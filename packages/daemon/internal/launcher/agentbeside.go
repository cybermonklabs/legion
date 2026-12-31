package launcher

import (
	"context"
	"errors"
	"fmt"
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

// besidePrograms are the programs beside one run of an agent. A nil one is of an agent that has none.
type besidePrograms struct {
	m        *manager
	life     context.Context
	programs context.Context
	end      context.CancelFunc
	commands []roleCommand
	running  sync.WaitGroup

	mu    sync.Mutex
	round *besideRound
	// over is set at the end of the run, after which nothing starts any more.
	over     bool
	released error
}

// besideRound is from a start of the programs to the end that release asks for.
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

// release ends the programs before Legion suspends the agent, and answers nil when each of them has given
// back what it holds: at Envoy, the agent's roles and its registration. After an error the agent must not be
// suspended. The end of ctx kills what still runs. Until resume, a second call has the answer of the first.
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

// resume starts the programs again beside the same agent, after a release that succeeded or failed. They
// know by legionacp.ResumedVariable that the agent itself did not start again.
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

// leave waits until the programs have ended with the agent, and kills them after within.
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

// keepBeside runs a program, and again after each end of it, until the agent ends or the programs leave. It
// answers how the program left.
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

// errBesideEnded is also for a program that ended with status 0 by itself.
var errBesideEnded = errors.New("it ended before it could give anything back")

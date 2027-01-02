package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type roleCommand struct {
	Argv       []string
	Env        []string
	Generation uint64
	Directory  string
	Stdout     io.Writer
	Stderr     io.Writer
	Leave      <-chan struct{}
	Joins      *joiners
	InHome     bool
}

const roleCommandDrain = 2 * time.Second

var (
	errNoRoleCommand     = errors.New("launcher: a command of the role is named by no argv")
	errNoRoleProgram     = errors.New("launcher: no generation of the role runs, so nothing runs beside one")
	errCommandLeft       = fmt.Errorf("launcher: the role's command still ran after the launcher ended it: %w", agentrun.ErrEndUnknown)
	errCommandLost       = fmt.Errorf("launcher: the parent of a command ended without saying how the command itself ended: %w", agentrun.ErrEndUnknown)
	errCommandUnreported = errors.New("launcher: the role-init of a command ended without saying how the command itself ended")
	errCommandsEnded     = errors.New("launcher: the commands of this generation of the role have ended, so no command of it starts")
)

const roleCommandsDir = "commands"

const roleCommandHomeEnv = "LEGION_ROLE_COMMAND_HOME"

func (m *manager) commandHome() (string, error) {
	if m.cfg.RolesDir == "" {
		return "", nil
	}
	commands := filepath.Join(m.cfg.RolesDir, RoleHomesDir, m.role, roleCommandsDir)
	if err := os.MkdirAll(commands, 0o755); err != nil {
		return "", fmt.Errorf("make the directory the role's commands run under: %w", err)
	}
	own, err := os.MkdirTemp(commands, "command-")
	if err != nil {
		return "", fmt.Errorf("make this command's own directory under the role's: %w", err)
	}
	return own, nil
}

func (m *manager) clearCommandHome(home string) {
	if home == "" {
		return
	}
	_ = rolefile.RemoveTree(home)
}

func commandEnvironment(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, line := range env {
		switch name, _, _ := strings.Cut(line, "="); name {
		case workspace.TaskRepositoryVariable, workspace.ReviewHeadEnv:
		default:
			kept = append(kept, line)
		}
	}
	return kept
}

func (m *manager) clearCommandHomes() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.roleCommands) > 0 || m.cfg.RolesDir == "" {
		return
	}
	_ = rolefile.RemoveTree(filepath.Join(m.cfg.RolesDir, RoleHomesDir, m.role, roleCommandsDir))
}

func (m *manager) Run(ctx context.Context, command roleCommand) error {
	return m.runForRole(ctx, command, false)
}

func (m *manager) Beside(ctx context.Context, command roleCommand) error {
	return m.runForRole(ctx, command, true)
}

func (m *manager) runForRole(ctx context.Context, command roleCommand, beside bool) error {
	if len(command.Argv) == 0 {
		return errNoRoleCommand
	}
	m.mu.Lock()
	active, generation := m.child, command.Generation
	switch {
	case generation != 0:
	case active != nil:
		generation = active.generation
	case m.lastExit != nil && m.lastExit.Generation != 0:
		generation = m.lastExit.Generation
	default:
		generation = 1
	}
	m.mu.Unlock()
	if beside && active == nil {
		return errNoRoleProgram
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hold, err := m.holdRoleCommand(generation, cancel)
	if err != nil {
		return err
	}
	defer m.clearCommandHomes()
	defer m.releaseRoleCommand(hold)
	if command.InHome && m.namespaced {
		if active == nil {
			return errNoRoleProgram
		}
		command.Generation = generation
		return m.runInHome(ctx, command, active)
	}
	home, err := m.commandHome()
	if err != nil {
		return err
	}
	defer m.clearCommandHome(home)
	stdout, stderr := command.Stdout, command.Stderr
	if stdout == nil || stderr == nil {
		toLog, toLogErr := m.roleOutput()
		if stdout == nil {
			stdout = toLog
		}
		if stderr == nil {
			stderr = toLogErr
		}
	}
	env := command.Env
	if env == nil {
		env = os.Environ()
	}
	env = commandEnvironment(env)
	if home != "" {
		env = append(env, roleCommandHomeEnv+"="+home)
	}
	if !m.namespaced {
		command.Env, command.Generation, command.Stdout, command.Stderr = env, generation, stdout, stderr
		return m.runInGroup(ctx, command)
	}
	process, err := newRoleProcess(RoleInitConfig{
		RoleCover: m.cfg.cover(), Role: m.role, Generation: generation, Argv: command.Argv,
		launch: m.cfg.roleInitLaunch, MicroVM: m.cfg.MicroVM, OwnHome: true,
	}, env, stdout, stderr)
	if err != nil {
		return err
	}
	process.output = []io.Writer{stdout, stderr}
	process.cmd.Dir = command.Directory
	process.cmd.WaitDelay = roleCommandDrain
	started, space, unheld, err := m.startInSpace(ctx, process.cmd)
	_ = process.write.Close()
	if err != nil {
		_ = process.status.Close()
		return fmt.Errorf("start %s for role %s: %w", command.Argv[0], m.role, err)
	}
	if unheld != nil {
		cancel()
	}
	wait := func() error {
		m.awaitHold(space)
		raw, _ := io.ReadAll(process.status)
		_ = process.status.Close()
		reported := parseStatus(raw)
		waitErr := process.cmd.Wait()
		started()
		flushRoleOutput(process.output)
		if swept := m.endSpaces(space); swept != nil && !m.letGoOfEnded(space, process.cmd.ProcessState) {
			return fmt.Errorf("%w: end what %s left of the role: %w", errCommandLeft, command.Argv[0], swept)
		}
		switch {
		case reported != nil:
			return exitedRoleCommand(command, exitOfStatus(*reported, generation))
		case process.cmd.ProcessState != nil && process.cmd.ProcessState.Exited() &&
			process.cmd.ProcessState.ExitCode() == RoleInitMissingCheckoutExit:
			return exitedRoleCommand(command, shimwire.LauncherExit{Generation: generation, Code: shimwire.LauncherExitMissingCheckout})
		case waitErr != nil:
			return fmt.Errorf("%s for role %s: %w", command.Argv[0], m.role, waitErr)
		}
		return fmt.Errorf("%w: %s for role %s", errCommandUnreported, command.Argv[0], m.role)
	}
	return endOfUnheld(unheld, m.awaitRoleCommand(ctx, command, wait, func() {
		_ = process.cmd.Process.Kill()
		_ = m.endSpaces(space)
	}))
}

// endOfUnheld tells why the namespace of a command was not held. A command that is left is told too: nobody
// may take back what it wrote.
func endOfUnheld(unheld, ended error) error {
	if unheld != nil && errors.Is(ended, errCommandLeft) {
		return fmt.Errorf("%w: %w", ended, unheld)
	}
	return cmp.Or(unheld, ended)
}

func (m *manager) roleOutput() (stdout, stderr io.Writer) {
	if m.log != nil {
		return m.log.writers(m.role)
	}
	return m.cfg.Stdout, m.stderr
}

func (m *manager) runInGroup(ctx context.Context, command roleCommand) error {
	cmd := exec.CommandContext(ctx, command.Argv[0], command.Argv[1:]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = command.Env, command.Stdout, command.Stderr
	cmd.Dir = command.Directory
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = roleCommandDrain
	started, err := command.Joins.start(cmd, m.startHeld)
	if err != nil {
		return fmt.Errorf("start %s for role %s: %w", command.Argv[0], m.role, err)
	}
	defer started()
	group := cmd.Process.Pid
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		select {
		case <-command.Leave:
			_ = cmd.Process.Signal(syscall.SIGTERM)
		case <-ended:
		}
	}()
	return m.awaitRoleCommand(ctx, command, func() error {
		waitErr := waitForGroup(cmd)
		if waitErr == nil {
			return nil
		}
		if ended := exitedRoleCommand(command, exitOf(cmd.ProcessState, command.Generation)); ended != nil {
			return ended
		}
		return fmt.Errorf("%s for role %s: %w", command.Argv[0], m.role, waitErr)
	}, func() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
	})
}

type roleCommandEnded struct {
	Exit shimwire.LauncherExit
	text string
}

func (e *roleCommandEnded) Error() string { return e.text }

func commandEnded(err error) (shimwire.LauncherExit, bool) {
	var ended *roleCommandEnded
	if !errors.As(err, &ended) {
		return shimwire.LauncherExit{}, false
	}
	return ended.Exit, true
}

func exitedRoleCommand(command roleCommand, exit shimwire.LauncherExit) error {
	switch {
	case exit.Signal != "":
		return &roleCommandEnded{Exit: exit, text: fmt.Sprintf("%s ended on %s", command.Argv[0], exit.Signal)}
	case exit.Code != 0:
		return &roleCommandEnded{Exit: exit, text: fmt.Sprintf("%s ended with exit %d", command.Argv[0], exit.Code)}
	}
	return nil
}

func (m *manager) startHeld(cmd *exec.Cmd) (func(), error) {
	if m.guard == nil {
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	pid, err := m.guard.startOfRun(cmd)
	if err != nil {
		return nil, err
	}
	return func() { m.guard.done(pid) }, nil
}

// startInSpace starts the role-init of a command unless the end of its run came first. In a microVM it
// also holds its namespace, or says why not.
func (m *manager) startInSpace(ctx context.Context, cmd *exec.Cmd) (started func(), space *roleSpace, unheld, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if started, err = m.startHeld(cmd); err == nil && m.cfg.MicroVM {
		space, unheld = m.holdLocked(cmd.Process.Pid)
	}
	return started, space, unheld, err
}

// awaitRoleCommand waits for a command, and ends it with ctx. One that outlives its end counts as left
// until it is gone.
func (m *manager) awaitRoleCommand(ctx context.Context, command roleCommand, wait func() error, end func()) error {
	done := make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case err := <-done:
		if err != nil && ctx.Err() != nil && !errors.Is(err, agentrun.ErrEndUnknown) {
			return ctx.Err()
		}
		return err
	case <-ctx.Done():
	}
	end()
	select {
	case err := <-done:
		if errors.Is(err, agentrun.ErrEndUnknown) {
			return err
		}
		return ctx.Err()
	case <-time.After(roleCommandDrain + time.Second):
		m.commandsLeft.Add(1)
		go func() {
			<-done
			m.commandsLeft.Add(-1)
		}()
		return fmt.Errorf("%w: %s", errCommandLeft, command.Argv[0])
	}
}

type roleCommandHold struct {
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
}

func (m *manager) holdRoleCommand(generation uint64, cancel context.CancelFunc) (*roleCommandHold, error) {
	hold := &roleCommandHold{generation: generation, cancel: cancel, done: make(chan struct{})}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.commandsEnded[0] || m.commandsEnded[generation] {
		return nil, fmt.Errorf("%w: generation %d of role %s", errCommandsEnded, generation, m.role)
	}
	if m.roleCommands == nil {
		m.roleCommands = map[*roleCommandHold]bool{}
	}
	m.roleCommands[hold] = true
	return hold, nil
}

func (m *manager) holdsCommands() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.roleCommands)
}

func (m *manager) releaseRoleCommand(hold *roleCommandHold) {
	m.mu.Lock()
	delete(m.roleCommands, hold)
	m.mu.Unlock()
	close(hold.done)
}

func (m *manager) endRoleCommands(generation uint64) {
	for _, hold := range m.cancelRoleCommands(generation) {
		<-hold.done
	}
}

// cancelRoleCommands ends the commands of generation and lets no other one start. It returns the ones
// it has cancelled and waits for none.
func (m *manager) cancelRoleCommands(generation uint64) []*roleCommandHold {
	m.mu.Lock()
	if m.commandsEnded == nil {
		m.commandsEnded = map[uint64]bool{}
	}
	m.commandsEnded[generation] = true
	holds := make([]*roleCommandHold, 0, len(m.roleCommands))
	for hold := range m.roleCommands {
		if generation == 0 || hold.generation == generation {
			holds = append(holds, hold)
		}
	}
	m.mu.Unlock()
	for _, hold := range holds {
		hold.cancel()
	}
	return holds
}

package launcher

import (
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

	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type roleCommand struct {
	Argv      []string
	Env       []string
	Directory string
	Stdout    io.Writer
	Stderr    io.Writer
}

const roleCommandDrain = 2 * time.Second

var (
	errNoRoleCommand     = errors.New("launcher: a command of the role is named by no argv")
	errNoRoleProgram     = errors.New("launcher: no generation of the role runs, so nothing runs beside one")
	errCommandLeft       = errors.New("launcher: the role's command still ran after the launcher ended it")
	errCommandUnreported = errors.New("launcher: the role-init of a command ended without saying how the command itself ended")
)

const roleCommandsDir = "commands"

// roleCommandHomeEnv names the directory one command of the role builds its own home and stage in.
// The launcher makes it, so it can remove that one directory when that command ends, also while
// other commands of the role still run. role-init takes it out of the environment before it starts
// the command, so the command itself never reads it.
const roleCommandHomeEnv = "LEGION_ROLE_COMMAND_HOME"

// commandHome makes the directory this command of the role runs under, inside the directory that
// holds the homes of the role's commands.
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

// clearCommandHome removes what one command of the role left in its own home.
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

// clearCommandHomes removes the directory the homes of the role's commands stand in. It runs after
// its own command has let its hold go, so the last command out takes the directory with it; a
// command that still runs holds it.
func (m *manager) clearCommandHomes() {
	m.mu.Lock()
	held := len(m.roleCommands)
	m.mu.Unlock()
	if held > 0 || m.cfg.RolesDir == "" {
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
	active, generation := m.child, uint64(1)
	switch {
	case active != nil:
		generation = active.generation
	case m.lastExit != nil && m.lastExit.Generation != 0:
		generation = m.lastExit.Generation
	}
	m.mu.Unlock()
	if beside && active == nil {
		return errNoRoleProgram
	}
	home, err := m.commandHome()
	if err != nil {
		return err
	}
	// The directory that holds the homes of the role's commands goes last, when no command holds it
	// any longer, and this command's own directory goes before this command lets its hold go.
	defer m.clearCommandHomes()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hold := m.holdRoleCommand(generation, cancel)
	defer m.releaseRoleCommand(hold)
	defer m.clearCommandHome(home)
	stdout, stderr := command.Stdout, command.Stderr
	if stdout == nil || stderr == nil {
		toLog, toLogErr := m.log.writers(m.role)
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
		cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
		cmd.Env, cmd.Stdout, cmd.Stderr = env, stdout, stderr
		cmd.Dir = command.Directory
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = roleCommandDrain
		started, err := m.startHeld(cmd)
		if err != nil {
			return fmt.Errorf("start %s for role %s: %w", command.Argv[0], m.role, err)
		}
		defer started()
		group := cmd.Process.Pid
		return awaitRoleCommand(ctx, command, func() error {
			waitErr := cmd.Wait()
			// A command that ended may have started processes of its own, and without namespaces
			// nothing else ends them: the launcher holds no handle on them after its hold goes, and
			// a later stop finds no command to cancel. They end with their group, here.
			_ = syscall.Kill(-group, syscall.SIGKILL)
			if waitErr == nil {
				return nil
			}
			if ended := exitedRoleCommand(command, exitOf(cmd.ProcessState, generation)); ended != nil {
				return ended
			}
			return fmt.Errorf("%s for role %s: %w", command.Argv[0], m.role, waitErr)
		}, func() {
			_ = syscall.Kill(-group, syscall.SIGKILL)
		})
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
	started, err := m.startHeld(process.cmd)
	_ = process.write.Close()
	if err != nil {
		_ = process.status.Close()
		return fmt.Errorf("start %s for role %s: %w", command.Argv[0], m.role, err)
	}
	defer started()
	roleInit := process.cmd.Process
	var user *os.File
	if m.cfg.MicroVM {
		if user, err = holdRoleNamespace(roleInit.Pid); err != nil {
			_ = roleInit.Kill()
			_ = process.status.Close()
			_ = process.cmd.Wait()
			return fmt.Errorf("hold the user namespace the role's command runs in, which the launcher ends it by: %w", err)
		}
		defer func() { _ = user.Close() }()
	}
	wait := func() error {
		raw, _ := io.ReadAll(process.status)
		_ = process.status.Close()
		reported := parseStatus(raw)
		waitErr := process.cmd.Wait()
		flushRoleOutput(process.output)
		if user != nil {
			if swept := sweepUserNamespace(user); swept != nil {
				return fmt.Errorf("end what %s left of the role: %w", command.Argv[0], swept)
			}
		}
		switch {
		case reported != nil:
			return exitedRoleCommand(command, exitOfStatus(*reported, generation))
		case waitErr != nil:
			return fmt.Errorf("%s for role %s: %w", command.Argv[0], m.role, waitErr)
		}
		return fmt.Errorf("%w: %s for role %s", errCommandUnreported, command.Argv[0], m.role)
	}
	return awaitRoleCommand(ctx, command, wait, func() {
		_ = roleInit.Kill()
		if user != nil {
			_ = sweepUserNamespace(user)
		}
	})
}

// roleCommandEnded says how a command of the role ended, when it did not end well. Exit is the end
// of the command itself, and is the same in a pod with namespaces and in one without. A caller that
// acts on one exit code reads it with commandEnded, and asks in no other way.
type roleCommandEnded struct {
	Exit shimwire.LauncherExit
	text string
}

func (e *roleCommandEnded) Error() string { return e.text }

// commandEnded gives the end a command of the role came to, and says whether the error carries one.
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
	pid, err := m.guard.start(cmd)
	if err != nil {
		return nil, err
	}
	return func() { m.guard.done(pid) }, nil
}

func awaitRoleCommand(ctx context.Context, command roleCommand, wait func() error, end func()) error {
	done := make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	end()
	select {
	case <-done:
		return ctx.Err()
	case <-time.After(roleCommandDrain + time.Second):
		return fmt.Errorf("%w: %s", errCommandLeft, command.Argv[0])
	}
}

type roleCommandHold struct {
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
}

func (m *manager) holdRoleCommand(generation uint64, cancel context.CancelFunc) *roleCommandHold {
	hold := &roleCommandHold{generation: generation, cancel: cancel, done: make(chan struct{})}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.roleCommands == nil {
		m.roleCommands = map[*roleCommandHold]bool{}
	}
	m.roleCommands[hold] = true
	return hold
}

func (m *manager) releaseRoleCommand(hold *roleCommandHold) {
	m.mu.Lock()
	delete(m.roleCommands, hold)
	m.mu.Unlock()
	close(hold.done)
}

// endRoleCommands ends the commands of one generation of the role and returns when nothing of them
// runs. The generation 0 means every command of the role, which is what the container's own stop
// ends. A command of a later generation is left alone: its own generation ends it.
func (m *manager) endRoleCommands(generation uint64) {
	m.mu.Lock()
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
	for _, hold := range holds {
		<-hold.done
	}
}

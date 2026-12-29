package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type roleCommand struct {
	Argv   []string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
}

const roleCommandDrain = 2 * time.Second

var (
	errNoRoleCommand = errors.New("launcher: a command of the role is named by no argv")
	errNoRoleProgram = errors.New("launcher: no generation of the role runs, so nothing runs beside one")
	errCommandLeft   = errors.New("launcher: the role's command still ran after the launcher ended it")
)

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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hold := m.holdRoleCommand(cancel)
	defer m.releaseRoleCommand(hold)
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
	if !m.namespaced {
		cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
		cmd.Env, cmd.Stdout, cmd.Stderr = env, stdout, stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = roleCommandDrain
		started, err := m.startHeld(cmd)
		if err != nil {
			return fmt.Errorf("start %s for role %s: %w", command.Argv[0], m.role, err)
		}
		defer started()
		group := cmd.Process.Pid
		return awaitRoleCommand(ctx, command, func() error { return cmd.Wait() }, func() {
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
		switch {
		case reported != nil:
			return exitedRoleCommand(command, exitOfStatus(*reported, generation))
		case waitErr != nil:
			return fmt.Errorf("%s for role %s: %w", command.Argv[0], m.role, waitErr)
		}
		return nil
	}
	return awaitRoleCommand(ctx, command, wait, func() {
		_ = roleInit.Kill()
		if user != nil {
			_ = sweepUserNamespace(user)
		}
	})
}

func exitedRoleCommand(command roleCommand, exit shimwire.LauncherExit) error {
	switch {
	case exit.Signal != "":
		return fmt.Errorf("%s ended on %s", command.Argv[0], exit.Signal)
	case exit.Code != 0:
		return fmt.Errorf("%s ended with exit %d", command.Argv[0], exit.Code)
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

type roleCommandHold struct{ cancel context.CancelFunc }

func (m *manager) holdRoleCommand(cancel context.CancelFunc) *roleCommandHold {
	hold := &roleCommandHold{cancel: cancel}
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
	defer m.mu.Unlock()
	delete(m.roleCommands, hold)
}

func (m *manager) endRoleCommands() {
	m.mu.Lock()
	holds := make([]*roleCommandHold, 0, len(m.roleCommands))
	for hold := range m.roleCommands {
		holds = append(holds, hold)
	}
	m.mu.Unlock()
	for _, hold := range holds {
		hold.cancel()
	}
}

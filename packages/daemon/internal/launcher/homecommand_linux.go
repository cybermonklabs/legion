//go:build linux

package launcher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type homeCommand struct {
	Argv      []string `json:"argv"`
	Env       []string `json:"env"`
	Directory string   `json:"directory"`
}

const homeCommandFiles = 3

func rolePair() (*net.UnixConn, *os.File, error) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	ours, theirs := os.NewFile(uintptr(pair[0]), "launcher"), os.NewFile(uintptr(pair[1]), "role")
	defer func() { _ = ours.Close() }()
	conn, err := net.FileConn(ours)
	if err != nil {
		_ = theirs.Close()
		return nil, nil, err
	}
	return conn.(*net.UnixConn), theirs, nil
}

func (m *manager) runInHome(ctx context.Context, command roleCommand, role *net.UnixConn) error {
	line, theirs, err := rolePair()
	if err != nil {
		return fmt.Errorf("the line to %s for role %s: %w", command.Argv[0], m.role, err)
	}
	defer func() { _ = line.Close() }()
	given, rights := []*os.File{theirs}, []int{int(theirs.Fd())}
	var outputs []*os.File
	var copied sync.WaitGroup
	for _, to := range []io.Writer{command.Stdout, command.Stderr} {
		read, write, failed := os.Pipe()
		if failed != nil {
			err = failed
			break
		}
		given, rights, outputs = append(given, write), append(rights, int(write.Fd())), append(outputs, read)
		copied.Go(func() {
			_, _ = io.Copy(to, read)
			_ = read.Close()
		})
	}
	ending := err == nil && !roleInitTakes(role, unix.UnixRights(rights...))
	for _, file := range given {
		_ = file.Close()
	}
	switch {
	case err != nil:
		return fmt.Errorf("the output of %s for role %s: %w", command.Argv[0], m.role, err)
	case ending:
		return context.Canceled
	}
	return awaitRoleCommand(ctx, command, func() error {
		_ = json.NewEncoder(line).Encode(homeCommand{Argv: command.Argv, Env: command.Env, Directory: command.Directory})
		raw, _ := io.ReadAll(line)
		for _, output := range outputs {
			_ = output.SetReadDeadline(time.Now().Add(roleCommandDrain))
		}
		copied.Wait()
		status := parseStatus(raw)
		switch {
		case !roleInitTakes(role, nil):
			return context.Canceled
		case status == nil:
			return fmt.Errorf("%w: %s for role %s", errCommandUnreported, command.Argv[0], m.role)
		}
		return exitedRoleCommand(command, exitOfStatus(*status, command.Generation))
	}, func() { _ = line.CloseWrite() })
}

func roleInitTakes(role *net.UnixConn, rights []byte) bool {
	_, _, err := role.WriteMsgUnix([]byte{0}, rights, nil)
	return err == nil
}

func serveHomeCommands(cfg RoleInitConfig) {
	body, rights := make([]byte, 1), make([]byte, unix.CmsgSpace(4*homeCommandFiles))
	for {
		n, held, _, _, err := unix.Recvmsg(cfg.StatusFD, body, rights, unix.MSG_CMSG_CLOEXEC)
		switch {
		case errors.Is(err, unix.EINTR), err == nil && n > 0 && held == 0:
			continue
		case err != nil || n == 0:
			return
		}
		if err := startHomeCommand(rights[:held]); err != nil {
			roleLogf(cfg, "role-init: start a command in the role's home: %v", err)
		}
	}
}

func startHomeCommand(rights []byte) error {
	messages, err := unix.ParseSocketControlMessage(rights)
	if err != nil {
		return err
	}
	var files []*os.File
	for _, message := range messages {
		fds, err := unix.ParseUnixRights(&message)
		if err != nil {
			return err
		}
		for _, fd := range fds {
			file := os.NewFile(uintptr(fd), "home command")
			defer func() { _ = file.Close() }()
			files = append(files, file)
		}
	}
	if len(files) != homeCommandFiles {
		return fmt.Errorf("the launcher gave %d descriptors, want %d", len(files), homeCommandFiles)
	}
	parent := exec.Command("/proc/self/exe", "launcher", HomeCommandSubcommand)
	parent.Args[0] = os.Args[0]
	parent.ExtraFiles, parent.Stdout, parent.Stderr = files[:1], files[1], files[2]
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		return err
	}
	return parent.Process.Release()
}

// HomeCommand is the parent of one command in the home of a role's program. It ends only when nothing of
// the command is left, and it ends the command when the launcher closes the line, which it also does by
// dying.
func HomeCommand() error {
	if err := adoptOrphans(); err != nil {
		return err
	}
	syscall.CloseOnExec(roleStatusFD)
	line := os.NewFile(roleStatusFD, "launcher")
	var asked homeCommand
	if err := json.NewDecoder(line).Decode(&asked); err != nil || len(asked.Argv) == 0 {
		return fmt.Errorf("read the command: %w", cmp.Or(err, errNoRoleCommand))
	}
	cmd := exec.Command(asked.Argv[0], asked.Argv[1:]...)
	cmd.Env, cmd.Dir = asked.Env, asked.Directory
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	enterRoleUserNamespace(0)(cmd.SysProcAttr)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", asked.Argv[0], err)
	}
	ended, closed := make(chan struct{}), make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	go func() {
		_, _ = io.Copy(io.Discard, line)
		close(closed)
	}()
	cut := false
	select {
	case <-ended:
	case <-closed:
		cut = true
		_ = cmd.Process.Kill()
		<-ended
	}
	for endRoleProcesses(RoleInitConfig{MicroVM: true}, cut) != nil {
		cut = true
		time.Sleep(namespaceReapPoll)
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok {
		_, _ = fmt.Fprintf(line, "%d", uint32(status))
	}
	return nil
}

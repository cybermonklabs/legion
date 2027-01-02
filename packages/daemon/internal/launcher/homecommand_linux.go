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
	"os/signal"
	"slices"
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

var reaping sync.Mutex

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

func (m *manager) runInHome(ctx context.Context, command roleCommand, active *child) error {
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
	ending := err == nil && !roleInitTakes(active.status, unix.UnixRights(rights...))
	for _, file := range given {
		_ = file.Close()
	}
	switch {
	case err != nil:
		return fmt.Errorf("the output of %s for role %s: %w", command.Argv[0], m.role, err)
	case ending:
		return context.Canceled
	}
	return m.awaitRoleCommand(ctx, command, func() error {
		_ = json.NewEncoder(line).Encode(homeCommand{Argv: command.Argv, Env: command.Env, Directory: command.Directory})
		raw, _ := io.ReadAll(line)
		for _, output := range outputs {
			_ = output.SetReadDeadline(time.Now().Add(roleCommandDrain))
		}
		copied.Wait()
		if status := parseStatus(raw); status != nil {
			ended := exitedRoleCommand(command, exitOfStatus(*status, command.Generation))
			if ended != nil && !roleInitTakes(active.status, nil) {
				return context.Canceled
			}
			return ended
		}
		if !roleInitTakes(active.status, nil) {
			m.awaitRoleEnd(active)
			return context.Canceled
		}
		return fmt.Errorf("%w: %s for role %s", errCommandLost, command.Argv[0], m.role)
	}, func() { _ = line.CloseWrite() })
}

func (m *manager) awaitRoleEnd(active *child) {
	for ; ; time.Sleep(namespaceReapPoll) {
		m.mu.Lock()
		held := m.spaces[active.space]
		m.mu.Unlock()
		if !held && errors.Is(active.process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
			return
		}
	}
}

func roleInitTakes(role *net.UnixConn, rights []byte) bool {
	_, _, err := role.WriteMsgUnix([]byte{0}, rights, nil)
	return err == nil
}

type homeParent struct {
	cmd  *exec.Cmd
	user *os.File
	line *os.File
}

func serveHomeCommands(cfg RoleInitConfig, broken chan<- *homeParent) {
	body, rights := make([]byte, 1), make([]byte, unix.CmsgSpace(4*homeCommandFiles))
	for {
		n, held, _, _, err := unix.Recvmsg(cfg.StatusFD, body, rights, unix.MSG_CMSG_CLOEXEC)
		switch {
		case errors.Is(err, unix.EINTR), err == nil && n > 0 && held == 0:
			continue
		case err != nil || n == 0:
			return
		}
		if err := startHomeCommand(rights[:held], broken); err != nil {
			roleLogf(cfg, "role-init: start a command in the role's home: %v", err)
		}
	}
}

func startHomeCommand(rights []byte, broken chan<- *homeParent) error {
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
			files = append(files, os.NewFile(uintptr(fd), "home command"))
		}
	}
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	if len(files) != homeCommandFiles {
		return fmt.Errorf("the launcher gave %d descriptors, want %d", len(files), homeCommandFiles)
	}
	cmd := exec.Command("/proc/self/exe", "launcher", HomeCommandSubcommand)
	cmd.Args[0] = os.Args[0]
	cmd.ExtraFiles, cmd.Stdout, cmd.Stderr = files[:1], files[1], files[2]
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	enterRoleUserNamespace(0)(cmd.SysProcAttr)
	if err := cmd.Start(); err != nil {
		return err
	}
	user, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	parent := &homeParent{cmd: cmd, user: user, line: files[0]}
	files = files[1:]
	go func() {
		if parent.wait() != nil {
			broken <- parent
			return
		}
		parent.close()
	}()
	return nil
}

func (p *homeParent) close() { _, _ = p.user.Close(), p.line.Close() }

func (p *homeParent) wait() error {
	for errors.Is(unix.Waitid(unix.P_PID, p.cmd.Process.Pid, nil, unix.WEXITED|unix.WSTOPPED|unix.WNOWAIT, nil), unix.EINTR) {
	}
	_ = p.cmd.Process.Kill()
	reaping.Lock()
	defer reaping.Unlock()
	return p.cmd.Wait()
}

func (p *homeParent) endRest(program int) error {
	defer p.close()
	var space unix.Stat_t
	if err := unix.Fstat(int(p.user.Fd()), &space); err != nil {
		return err
	}
	seen := map[descendant]bool{}
	return endEvery(func() ([]descendant, error) {
		pids, err := procPIDs("/proc")
		slices.Sort(pids)
		var left []descendant
		for _, pid := range slices.Backward(pids) {
			process, in, _ := inUserNamespaces(pid, []unix.Stat_t{space})
			if !in && process.parent == os.Getpid() && pid != program {
				state, _, _, _, there, _ := readStat("/proc", pid)
				task, _ := readLiveTask("/proc", pid, state)
				in, process.live = there && task == 0, task != 0
			}
			if !in {
				continue
			}
			same := descendant{pid: pid, start: process.start}
			if process.live {
				seen[same] = true
				_ = killListed(process)
			} else {
				if seen[same] && process.parent == os.Getpid() {
					killGroup(pid)
				}
				_, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
			}
			left = append(left, process)
		}
		return left, err
	})
}

// HomeCommand is the parent of one command in the home of a role's program. It ends only when nothing of
// the command is left, and it ends the command when the launcher closes the line, which it also does by
// dying. It outlives the SIGTERM that role-init sends to each process of an ending role.
func HomeCommand() error {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGTERM)
	if err := errors.Join(adoptOrphans(), unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)); err != nil {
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

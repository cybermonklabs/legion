//go:build linux

package toolwrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// NamespaceAttrs makes a toolwrap the init of a private namespace. It needs
// CAP_SYS_ADMIN inside the new user namespace only to mount its own procfs;
// startDroppingAmbient clears that capability before executing the tool.
func NamespaceAttrs() *syscall.SysProcAttr {
	uid, gid := os.Getuid(), os.Getgid()
	return &syscall.SysProcAttr{
		Setsid:      true,
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: max(uid, 1), HostID: uid, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
		AmbientCaps: []uintptr{unix.CAP_SYS_ADMIN},
	}
}

// CheckNamespace runs exactly the same setup as a call, without releasing a tool.
func CheckNamespace(ctx context.Context, binary string) error {
	cmd := exec.CommandContext(ctx, binary, ModeProbeNamespace)
	cmd.SysProcAttr = NamespaceAttrs()
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("private PID namespace probe: %w: %s", err, bytes.TrimSpace(out))
	}
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return fmt.Errorf("private PID namespace needs process descriptors: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		return fmt.Errorf("signal through a process descriptor: %w", err)
	}
	return nil
}

func (w *wrapped) superviseNamespace(terms <-chan os.Signal) {
	leader := w.cmd.Process.Pid
	exited := make(chan error, 1)
	go func() {
		for {
			var info unix.Siginfo
			err := unix.Waitid(unix.P_PID, leader, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if !errors.Is(err, unix.EINTR) {
				exited <- err
				return
			}
		}
	}()
	var deadline <-chan time.Time
	if !w.rec.DeadlineAt.IsZero() {
		timer := time.NewTimer(time.Until(w.rec.DeadlineAt))
		defer timer.Stop()
		deadline = timer.C
	}
	var stopErr error
	select {
	case stopErr = <-exited:
	case <-terms:
		w.rec.Ended = EndedCancelled
	case <-deadline:
		w.rec.Ended = EndedTimeout
	}
	if w.rec.Ended != "" || stopErr != nil {
		// PID 1 is excluded by kill(-1). The dead leader still reserves its ID.
		if err := unix.Kill(-1, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
			stopErr = errors.Join(stopErr, err)
		}
	} else if err := unix.Kill(-leader, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		stopErr = err
	}
	_ = w.cmd.Wait()
	w.rec.RunNS = time.Since(w.releasedAt).Nanoseconds()
	if w.rec.Ended != "" || stopErr != nil {
		stopErr = errors.Join(stopErr, stopNamespace())
	} else {
		stopErr = waitNamespaceGroup(leader)
		if stopErr == nil {
			w.rec.Background, stopErr = namespaceChildren()
		}
	}
	if stopErr != nil {
		fmt.Fprintln(os.Stderr, "toolwrap: cannot confirm namespace cleanup:", stopErr)
		w.rec.Ended = EndedLost
	}
	oldForms := maskForms(w.spec.Env, w.spec.SecretEnv)
	for i := range w.rec.Background {
		if len(oldForms) == 0 {
			break
		}
		p := &w.rec.Background[i]
		var name strings.Builder
		if err := maskOutput(&name, strings.NewReader(p.Command), oldForms); err != nil {
			p.Command = "[not available]"
		} else {
			p.Command = name.String()
		}
	}
	keep := len(w.rec.Background) != 0 && w.rec.Ended == ""
	w.completeCapture(keep)
	w.rec.State = StateExited
	if state := w.cmd.ProcessState; state != nil {
		code := state.ExitCode()
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
			w.rec.Signal = unix.SignalName(status.Signal())
		}
		w.rec.ExitCode = &code
	}
	if err := WriteRecord(w.spec.Record, &w.rec); err != nil {
		fmt.Fprintln(os.Stderr, "toolwrap:", err)
		return
	}
	if keep {
		w.keepBackground(terms)
	}
}

func waitNamespaceGroup(group int) error {
	until := time.Now().Add(KillBound)
	for {
		pid, err := unix.Wait4(-group, nil, unix.WNOHANG, nil)
		switch {
		case errors.Is(err, unix.ECHILD):
			return nil
		case errors.Is(err, unix.EINTR), pid > 0:
			continue
		case err != nil:
			return err
		case !time.Now().Before(until):
			return errors.New("tool's original group did not become empty")
		default:
			time.Sleep(pollEvery)
		}
	}
}

func (w *wrapped) keepBackground(terms <-chan os.Signal) {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		empty, err := reapedNamespace()
		if empty || err != nil {
			return
		}
		select {
		case <-terms:
			if err := stopNamespace(); err != nil {
				fmt.Fprintln(os.Stderr, "toolwrap: cannot confirm background cleanup:", err)
			}
			return
		case <-tick.C:
		}
	}
}

func PrepareNamespace() error {
	if os.Getpid() != 1 {
		return errors.New("toolwrap is not the namespace init")
	}
	if err := unix.Mount("", "/", "", unix.MS_PRIVATE|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("make tool mounts private: %w", err)
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NODEV|unix.MS_NOSUID|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount the tool's own /proc: %w", err)
	}
	if self, err := os.Readlink("/proc/self"); err != nil || self != "1" {
		return fmt.Errorf("tool /proc does not name its init as PID 1: %q, %v", self, err)
	}
	return nil
}

func reapedNamespace() (bool, error) {
	for {
		pid, err := unix.Wait4(-1, nil, unix.WNOHANG, nil)
		switch {
		case errors.Is(err, unix.ECHILD):
			return true, nil
		case errors.Is(err, unix.EINTR), pid > 0:
			continue
		default:
			return false, err
		}
	}
}

// stopNamespace is called only by PID 1 after its leader was reaped. Repeat the
// broadcast while reaping so a concurrent fork cannot survive a successful stop.
func stopNamespace() error {
	if os.Getpid() != 1 {
		return errors.New("cannot stop a tool namespace from outside its init")
	}
	until := time.Now().Add(KillBound)
	for {
		if err := unix.Kill(-1, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
			return err
		}
		empty, err := reapedNamespace()
		if empty || err != nil {
			return err
		}
		if !time.Now().Before(until) {
			return errors.New("tool namespace did not become empty")
		}
		time.Sleep(pollEvery)
	}
}

func namespaceChildren() ([]BackgroundProcess, error) {
	if os.Getpid() != 1 {
		return nil, errors.New("cannot list a tool namespace from outside its init")
	}
	if empty, err := reapedNamespace(); empty || err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var children []BackgroundProcess
	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 1 {
			continue
		}
		if _, live := StartTime(pid); !live {
			continue
		}
		comm, _ := os.ReadFile("/proc/" + ent.Name() + "/comm")
		children = append(children, BackgroundProcess{PID: pid, Command: strings.TrimSuffix(string(comm), "\n")})
	}
	return children, nil
}

// SignalKnown uses a process descriptor to prevent PID reuse between checking
// the recorded start time and sending the signal. A missing original is already
// gone; an unreadable descriptor is not proof of cleanup.
func SignalKnown(pid int, start uint64, sig syscall.Signal) error {
	if !Alive(pid, start) {
		return nil
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if !Alive(pid, start) {
		return nil
	}
	if err := unix.PidfdSendSignal(fd, sig, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	return nil
}

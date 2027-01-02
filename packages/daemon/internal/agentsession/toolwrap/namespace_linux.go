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

// maxIDLines is the kernel's bound on the lines of one uid_map or gid_map.
const maxIDLines = 340

// NamespaceAttrsFor is NamespaceAttrs for a namespace whose tools run as tool, or exactly
// NamespaceAttrs when tool is nil. The tool's uid, primary group and every supplementary group
// are mapped to themselves, so the tool keeps outside the namespace the user and groups that
// decide what it may open, and toolwrap can switch to them: setgroups stays allowed, and toolwrap
// holds CAP_SETUID and CAP_SETGID in the namespace to switch, and CAP_KILL to stop a tool that no
// longer shares its user. The process that starts it writes these maps, which needs CAP_SETUID
// and CAP_SETGID where it runs. The tool itself keeps no capability.
func NamespaceAttrsFor(tool *Identity) (*syscall.SysProcAttr, error) {
	attrs := NamespaceAttrs()
	if tool == nil {
		return attrs, nil
	}
	self := attrs.UidMappings[0]
	if int(tool.UID) == self.ContainerID || int(tool.UID) == self.HostID {
		return nil, fmt.Errorf("the tool user %d is also toolwrap's user in or outside its namespace", tool.UID)
	}
	attrs.UidMappings = append(attrs.UidMappings, syscall.SysProcIDMap{ContainerID: int(tool.UID), HostID: int(tool.UID), Size: 1})
	mapped := map[uint32]bool{uint32(attrs.GidMappings[0].HostID): true}
	for _, gid := range append([]uint32{tool.GID}, tool.Groups...) {
		if !mapped[gid] {
			mapped[gid] = true
			attrs.GidMappings = append(attrs.GidMappings, syscall.SysProcIDMap{ContainerID: int(gid), HostID: int(gid), Size: 1})
		}
	}
	if len(attrs.GidMappings) > maxIDLines {
		return nil, fmt.Errorf("the tool user's %d groups exceed the kernel's %d lines of a group map", len(attrs.GidMappings)-1, maxIDLines)
	}
	attrs.GidMappingsEnableSetgroups = true
	attrs.AmbientCaps = append(attrs.AmbientCaps, unix.CAP_SETUID, unix.CAP_SETGID, unix.CAP_KILL)
	return attrs, nil
}

// CheckNamespace runs a bounded, fixed held tool before enabling the backend.
func CheckNamespace(ctx context.Context, binary string) error {
	return CheckNamespaceFor(ctx, binary, nil)
}

// CheckNamespaceFor is CheckNamespace for tools that run as tool: the probe's held tool runs as
// that user, so the maps, the switch to the user and its groups, and a stop across users are
// proven before any call relies on them.
func CheckNamespaceFor(ctx context.Context, binary string, tool *Identity) error {
	attrs, err := NamespaceAttrsFor(tool)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "legion-tool-namespace-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	args := []string{ModeProbeNamespace, dir}
	if tool != nil {
		// The tool user reaches only its own directory below this one, which the probe makes.
		if err := os.Chmod(dir, 0o711); err != nil {
			return err
		}
		args = append(args, tool.Flag())
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.SysProcAttr = attrs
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
	go func() { exited <- waitToolLeader(leader) }()
	var deadline <-chan time.Time
	if !w.rec.DeadlineAt.IsZero() {
		timer := time.NewTimer(time.Until(w.rec.DeadlineAt))
		defer timer.Stop()
		deadline = timer.C
	}
	grace := time.Duration(w.spec.Grace) * time.Millisecond
	var escalate <-chan time.Time
	var graceUntil time.Time
	var stopErr error
	stop := func(why Ending) {
		if w.rec.Ended == "" {
			w.rec.Ended = why
			w.capture.stop()
			stopErr = errors.Join(stopErr, signalNamespace(unix.SIGTERM))
			escalate = time.After(grace)
			graceUntil = time.Now().Add(grace)
		}
	}
wait:
	for {
		select {
		case err := <-exited:
			if err != nil {
				stopErr = errors.Join(stopErr, fmt.Errorf("wait for tool leader before reaping it: %w", err), signalNamespace(unix.SIGKILL))
			}
			break wait
		case <-terms:
			stop(EndedCancelled)
		case <-deadline:
			stop(EndedTimeout)
		case <-escalate:
			stopErr = errors.Join(stopErr, signalNamespace(unix.SIGKILL))
			escalate = nil
		}
	}
	w.rec.RunNS = time.Since(w.releasedAt).Nanoseconds()
	if w.rec.Ended == "" && stopErr == nil {
		stopErr = stopOriginalGroup(leader, grace)
	}
	_ = w.cmd.Wait()
	if w.rec.Ended != "" || stopErr != nil {
		stopErr = errors.Join(stopErr, endNamespace(graceUntil))
	} else {
		w.rec.Background, stopErr = namespaceChildren()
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

func stopOriginalGroup(leader int, grace time.Duration) error {
	var errs, listErr error
	signal := func(sig unix.Signal) {
		if err := unix.Kill(-leader, sig); err != nil && !errors.Is(err, unix.ESRCH) {
			errs = errors.Join(errs, fmt.Errorf("signal tool group with %s: %w", unix.SignalName(sig), err))
		}
	}
	empty := func() bool {
		members, err := groupMembers(leader, 0)
		listErr = err
		return err == nil && len(members) == 0
	}
	signal(unix.SIGTERM)
	WaitFor(grace, empty)
	signal(unix.SIGKILL)
	if !WaitFor(KillBound, empty) {
		errs = errors.Join(errs, listErr, errors.New("tool's original group did not become empty"))
	}
	return errs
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
			until := time.Now().Add(time.Duration(w.spec.Grace) * time.Millisecond)
			if err := errors.Join(signalNamespace(unix.SIGTERM), endNamespace(until)); err != nil {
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

func signalNamespace(sig unix.Signal) error {
	if os.Getpid() != 1 {
		return errors.New("cannot signal a tool namespace from outside its init")
	}
	if err := unix.Kill(-1, sig); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("signal tool namespace with %s: %w", unix.SignalName(sig), err)
	}
	return nil
}

func endNamespace(until time.Time) error {
	WaitFor(time.Until(until), func() bool {
		empty, err := reapedNamespace()
		return empty || err != nil
	})
	return stopNamespace()
}

func stopNamespace() error {
	until := time.Now().Add(KillBound)
	for {
		if err := signalNamespace(unix.SIGKILL); err != nil {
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

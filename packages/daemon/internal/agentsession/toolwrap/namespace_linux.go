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

// CheckNamespace runs a bounded, fixed held tool before enabling the backend.
func CheckNamespace(ctx context.Context, binary string) error {
	dir, err := os.MkdirTemp("", "legion-tool-namespace-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, binary, ModeProbeNamespace, dir)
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

// superviseNamespace stops a namespaced call as supervise stops a group call: SIGTERM, then
// SIGKILL once Spec.Grace has passed. A cancel or deadline signals the whole namespace; a normal
// exit signals only the original process group, so processes that left it are kept.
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
		// The leader is not reaped yet, so its ID still names only the original group.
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

// stopOriginalGroup ends the tool's process group after its leader exited by itself. The caller
// has not reaped the leader, so no other group can take its ID while these signals are sent. The
// final SIGKILL also reaches a member forked during the grace. Processes that left the group stay.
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

// signalNamespace sends sig to every process of the tool namespace except its init. Only PID 1
// may: from any other process, kill(-1) would reach the executor's own namespace.
func signalNamespace(sig unix.Signal) error {
	if os.Getpid() != 1 {
		return errors.New("cannot signal a tool namespace from outside its init")
	}
	if err := unix.Kill(-1, sig); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("signal tool namespace with %s: %w", unix.SignalName(sig), err)
	}
	return nil
}

// endNamespace reaps until the namespace is empty or until has passed, then stops what is left.
func endNamespace(until time.Time) error {
	WaitFor(time.Until(until), func() bool {
		empty, err := reapedNamespace()
		return empty || err != nil
	})
	return stopNamespace()
}

// stopNamespace is called only by PID 1 after its leader was reaped. Repeat the
// broadcast while reaping so a concurrent fork cannot survive a successful stop.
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

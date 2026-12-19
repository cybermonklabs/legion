//go:build linux

package paneuser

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

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// watchExit watches cmd's process for its exit without reaping it: exited closes once the
// process has exited, and reap reaps it and answers cmd.Wait's error, which a caller calls once
// exited has closed. The process stays a zombie until then, so its pid — which is the id of the
// session it leads (Host) — is taken by no other process, and the end of a helper that would not
// stop (OpEnd) can name that session with no other session of the same id standing beside it.
func watchExit(cmd *exec.Cmd) (exited <-chan struct{}, reap func() error) {
	done := make(chan struct{})
	pid := cmd.Process.Pid
	go func() {
		defer close(done)
		for {
			var info unix.Siginfo
			// WNOWAIT leaves the process to be reaped by cmd.Wait. An error other than EINTR —
			// ECHILD, a process something else reaped — leaves nothing to wait for.
			if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
				return
			}
		}
	}()
	return done, cmd.Wait
}

// endPoll is how often an end asks whether a session's processes have gone: as procgroup's own
// stop asks of a group, short enough that an end costs little past the processes' exit, long
// enough that a process that will not go costs a few dozen scans of /proc.
const endPoll = 20 * time.Millisecond

// EndSession ends every process of this user's in session, the session of a helper the daemon
// told to stop and that did not stop (OpEnd): it is the session the daemon's own child leads,
// sudo's or the helper's, and so every process of this user's in it was started for that one op,
// by the helper or by something the helper started. A process that left the session (setsid) is
// not in it: the detached codegraph build of warm-codegraph is the one such process a helper
// starts, on purpose.
//
// The end is in order first: each such process is sent SIGTERM and then SIGCONT, so a helper the
// pane user stopped goes on and handles the SIGTERM as a daemon's stop — it ends the group of
// every child it started, git's lock files removed by git's own handler, and answers — and each
// is given the grace and the delay such a stop takes (procgroup). Whatever is left then is
// killed, the scan repeated until nothing of the session's is left or ctx ends.
//
// A process is read by its own /proc entry, its session and its real uid, through a pidfd opened
// before the read, so a signal reaches the process that was read and never one that took its pid
// since. Only this user's processes are signalled; sudo, the session's leader where there is one,
// is root's, and ends itself once its command has ended.
func EndSession(ctx context.Context, session int) error {
	own, err := unix.Getsid(0)
	switch {
	case session <= 1:
		return fmt.Errorf("the session to end is %d, which is no helper's", session)
	case err != nil:
		return fmt.Errorf("read this helper's own session: %w", err)
	case session == own:
		return fmt.Errorf("the session to end, %d, is this end's own", session)
	}
	uid := os.Getuid()
	if _, err := signalSession(session, uid, syscall.SIGTERM, syscall.SIGCONT); err != nil {
		return err
	}
	if sessionGone(ctx, session, uid, procgroup.StopGraceNow()+procgroup.WaitDelayNow()) {
		return nil
	}
	for {
		left, err := signalSession(session, uid, syscall.SIGKILL)
		if err != nil {
			return err
		}
		if left == 0 || sessionGone(ctx, session, uid, endPoll) {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%d processes of the session %d were still there when this end's own bound passed", left, session)
		}
	}
}

// sessionGone is whether no process of uid's is left in session within span, asked every
// endPoll; it gives up early, answering false, where ctx ends.
func sessionGone(ctx context.Context, session, uid int, span time.Duration) bool {
	deadline := time.Now().Add(span)
	for {
		left, err := signalSession(session, uid)
		if err == nil && left == 0 {
			return true
		}
		if time.Now().After(deadline) || backoff.Sleep(ctx, endPoll) != nil {
			return false
		}
	}
}

// signalSession sends each of signals, in order, to every process of uid's in session, and
// answers how many it found; with no signals it only counts them.
func signalSession(session, uid int, signals ...syscall.Signal) (int, error) {
	dir, err := os.Open("/proc")
	if err != nil {
		return 0, fmt.Errorf("list the processes of /proc: %w", err)
	}
	names, err := dir.Readdirnames(-1)
	_ = dir.Close()
	if err != nil {
		return 0, fmt.Errorf("list the processes of /proc: %w", err)
	}
	found := 0
	for _, name := range fault.ProcNames(names) {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 || !inSessionOf(pid, session, uid) {
			continue
		}
		if len(signals) == 0 {
			found++
			continue
		}
		if signalled, err := signalMember(pid, session, uid, signals); err != nil {
			return found, err
		} else if signalled {
			found++
		}
	}
	return found, nil
}

// signalMember sends signals to pid, which a read of /proc just found to be a process of uid's
// in session, where it still is one, and answers whether it is. The pidfd is opened before
// /proc is read again, so where pid has since gone and its number been taken by another
// process, that read is of that process and the signal reaches neither: a pidfd names the
// process it was opened on. A kernel with no pidfd (ENOSYS) is signalled by pid, read first.
func signalMember(pid, session, uid int, signals []syscall.Signal) (bool, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	switch f := fault.ProcError(fault.ProcSignal, err); {
	case f == nil:
		defer unix.Close(fd)
	case f.Class == fault.Gone:
		return false, nil
	case f.Code == fault.ProcUnsupported:
		fd = -1
	default:
		return false, fmt.Errorf("open process %d: %w", pid, err)
	}
	if !inSessionOf(pid, session, uid) {
		return false, nil
	}
	for _, signal := range signals {
		var f *fault.Error
		if fd >= 0 {
			err = unix.PidfdSendSignal(fd, signal, nil, 0)
			f = fault.ProcError(fault.ProcSignal, err)
		} else {
			err = unix.Kill(pid, signal)
			f = fault.ProcKillError(err)
		}
		if f != nil && f.Class != fault.Gone {
			return true, fmt.Errorf("signal process %d of the session %d: %w", pid, session, err)
		}
	}
	return true, nil
}

// inSessionOf is whether pid is a process whose real uid is uid, in session, and not yet a
// zombie, as /proc reads it. A process that is gone, or whose entry this user may not read, is
// not.
func inSessionOf(pid, session, uid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// The fields after the name, which ends at the last ')' since a name may hold one: the
	// state, the parent, the process group and the session (proc(5)).
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 4 || fields[0] == "Z" || fields[0] == "X" || fields[3] != strconv.Itoa(session) {
		return false
	}
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if ids, ok := strings.CutPrefix(line, "Uid:"); ok {
			real := strings.Fields(ids)
			return len(real) > 0 && real[0] == strconv.Itoa(uid)
		}
	}
	return false
}

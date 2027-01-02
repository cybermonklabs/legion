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

	"github.com/cybermonklabs/legion/packages/daemon/internal/backoff"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

func watchExit(cmd *exec.Cmd) (exited <-chan struct{}, reap func() error) {
	done := make(chan struct{})
	pid := cmd.Process.Pid
	go func() {
		defer close(done)
		for {
			var info unix.Siginfo
			if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
				return
			}
		}
	}()
	return done, cmd.Wait
}

const endPoll = 20 * time.Millisecond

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
		if err != nil || pid <= 1 {
			continue
		}
		if sid, err := unix.Getsid(pid); err == nil && sid != session {
			continue
		}
		if !inSessionOf(pid, session, uid) {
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

func inSessionOf(pid, session, uid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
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

//go:build linux

package daemon

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
)

const (
	stoppedHelperCldExited    = 1
	stoppedHelperCldKilled    = 2
	stoppedHelperCldDumped    = 3
	stoppedHelperCldStopped   = 5
	stoppedHelperCldContinued = 6
)

type stoppedHelperChild struct {
	exited, reaped atomic.Bool
}

func watchStoppedHelperChild(t *testing.T, trace, name string, pid int) *stoppedHelperChild {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("open a pidfd on %s, pid %d: %v", name, pid, err)
	}
	stoppedHelperRecord(trace, name+"_watched", paneusertest.Monotonic(), map[string]any{"pid": pid})
	w := &stoppedHelperChild{}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go w.follow(ctx, trace, name, fd)
	return w
}

func (w *stoppedHelperChild) follow(ctx context.Context, trace, name string, fd int) {
	defer unix.Close(fd)
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err == nil && info.Code == stoppedHelperCldStopped {
			stoppedHelperRecord(trace, name+"_stopped", paneusertest.Monotonic(), map[string]any{"seen_by": "waitid WSTOPPED on its pidfd"})
		}
		break
	}
	for !w.exited.Load() {
		if ctx.Err() != nil {
			return
		}
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 50)
		if err != nil && !errors.Is(err, unix.EINTR) {
			stoppedHelperRecord(trace, name+"_unwatched", paneusertest.Monotonic(), map[string]any{"error": err.Error()})
			return
		}
		if ready > 0 {
			state := "reaped"
			var info unix.Siginfo
			if err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil); err == nil {
				state = stoppedHelperChildCode(info.Code)
			}
			stoppedHelperRecord(trace, name+"_exited", paneusertest.Monotonic(), map[string]any{"state": state, "seen_by": "poll on its pidfd"})
			w.exited.Store(true)
		}
	}
	unreaped := paneusertest.Monotonic()
	for ctx.Err() == nil {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
		now := paneusertest.Monotonic()
		if errors.Is(err, unix.ECHILD) {
			stoppedHelperRecord(trace, name+"_reaped", now, map[string]any{"unreaped_at_mono_ns": unreaped, "seen_by": "waitid WNOHANG|WNOWAIT on its pidfd answers ECHILD, asked every 100µs"})
			w.reaped.Store(true)
			return
		}
		unreaped = now
		time.Sleep(100 * time.Microsecond)
	}
}

func stoppedHelperChildCode(code int32) string {
	switch code {
	case stoppedHelperCldExited:
		return "exited"
	case stoppedHelperCldKilled:
		return "killed"
	case stoppedHelperCldDumped:
		return "dumped"
	case stoppedHelperCldStopped:
		return "stopped"
	case stoppedHelperCldContinued:
		return "continued"
	}
	return "code " + strconv.Itoa(int(code))
}

package subreaper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"golang.org/x/sys/unix"
)

const (
	firstRetry = 100 * time.Millisecond
	lastRetry  = 5 * time.Second
)

func (g *Guard) Serve(logf func(format string, args ...any)) (stop func(), err error) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return nil, fmt.Errorf("make this process its descendants' child subreaper: %w", err)
	}
	exits := g.exits
	if exits == nil {
		exits = make(chan os.Signal, 1)
		signal.Notify(exits, syscall.SIGCHLD)
	}
	after := time.After
	if g.clock != nil {
		after = g.clock.After
	}
	ended, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		defer signal.Stop(exits)
		var retry time.Duration
		woke := "start"
		for {
			reaped, err := g.pass()
			var again <-chan time.Time
			if err != nil {
				retry = min(max(2*retry, firstRetry), lastRetry)
				logf("reap this process's exited orphans: %v; trying again in %s", err, retry)
				again = after(retry)
			} else {
				retry = 0
			}
			if g.passed != nil {
				g.passed(reaped, woke)
			}
			select {
			case <-ended:
				return
			case <-exits:
				woke = "sigchld"
			case <-g.again:
				woke = "done"
			case <-again:
				woke = "retry"
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(ended) })
		<-finished
	}, nil
}

// EndScope seals child starts and reaps descendants, including detached ones.
func (g *Guard) EndScope(ctx context.Context) error {
	g.mu.Lock()
	g.sealed = true
	g.mu.Unlock()
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, syscall.SIGCHLD)
	defer signal.Stop(exits)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.ECHILD) {
			return nil
		}
		if err != nil && !errors.Is(err, syscall.EINTR) {
			return err
		}
		if pid > 0 || errors.Is(err, syscall.EINTR) {
			continue
		}
		entries, err := os.ReadDir(g.proc)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child, err := strconv.Atoi(entry.Name())
			if err != nil || child <= 1 || child == os.Getpid() {
				continue
			}
			fd, openErr := unix.PidfdOpen(child, 0)
			result, err := syscall.Wait4(child, nil, syscall.WNOHANG, nil)
			if err == nil && result == 0 {
				if openErr != nil && !errors.Is(openErr, syscall.ESRCH) {
					return openErr
				}
				if openErr == nil {
					err = unix.PidfdSendSignal(fd, syscall.SIGKILL, nil, 0)
				}
			}
			if openErr == nil {
				_ = unix.Close(fd)
			}
			if err != nil && !errors.Is(err, syscall.ECHILD) && !errors.Is(err, syscall.EINTR) && !errors.Is(err, syscall.ESRCH) {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exits:
		}
	}
}

func (g *Guard) pass() ([]int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entries, err := os.ReadDir(g.proc)
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	self := os.Getpid()
	var reaped []int
	for _, entry := range fault.ProcEntries(entries) {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || pid == self || g.pids[pid] > 0 {
			continue
		}
		got, err := syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
		if f := fault.ProcWaitError(err); f != nil && f.Class != fault.Gone {
			return reaped, fmt.Errorf("reap process %d: %w", pid, f.Err)
		}
		if got == pid {
			reaped = append(reaped, pid)
		}
	}
	return reaped, nil
}

func (g *Guard) KillChildren(ctx context.Context) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	tasks := g.proc + "/" + strconv.Itoa(os.Getpid()) + "/task"
	var failed []error
	seen := map[string]bool{}
	fail := func(err error) {
		if !seen[err.Error()] {
			seen[err.Error()] = true
			failed = append(failed, err)
		}
	}
	for {
		err := unix.Waitid(unix.P_ALL, 0, nil, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
		if errors.Is(err, unix.ECHILD) {
			return nil
		}
		if err != nil && !errors.Is(err, unix.EINTR) {
			fail(err)
		}
		killEachChild(g.proc, tasks, fail)
		select {
		case <-ctx.Done():
			fail(ctx.Err())
			return errors.Join(failed...)
		case <-tick.C:
		}
	}
}

func killEachChild(proc, tasks string, fail func(error)) {
	threads, err := os.ReadDir(tasks)
	if err != nil {
		fail(err)
		return
	}
	for _, thread := range threads {
		children, err := os.ReadFile(tasks + "/" + thread.Name() + "/children")
		if errors.Is(err, os.ErrNotExist) {
			entries, err := os.ReadDir(proc)
			if err != nil {
				fail(err)
				return
			}
			killEachProcessThatIsAChild(entries, killChild, fail)
			return
		}
		if err != nil {
			fail(err)
			continue
		}
		for _, word := range strings.Fields(string(children)) {
			pid, err := strconv.Atoi(word)
			if err != nil {
				fail(err)
				continue
			}
			if err := killChild(pid); err != nil {
				fail(fmt.Errorf("kill worker child %d: %w", pid, err))
			}
		}
	}
}

func killEachProcessThatIsAChild(entries []os.DirEntry, kill func(int) error, fail func(error)) {
	for _, entry := range fault.ProcEntries(entries) {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if err := kill(pid); err != nil {
			fail(fmt.Errorf("kill worker child %d: %w", pid, err))
		}
	}
}

func killChild(pid int) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var exited unix.Siginfo
	err = unix.Waitid(unix.P_PIDFD, fd, &exited, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
	if errors.Is(err, unix.ECHILD) || errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	if exited.Signo == int32(unix.SIGCHLD) {
		return nil
	}
	err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}

package subreaper

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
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

func (g *Guard) pass() ([]int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entries, err := os.ReadDir(g.proc)
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	self := os.Getpid()
	var reaped []int
	for _, entry := range entries {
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

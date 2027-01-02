package subreaper

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

type Guard struct {
	mu     sync.Mutex
	pids   map[int]int
	sealed bool
	proc   string
	again  chan struct{}
	passed func(reaped []int, woke string)
	exits  chan os.Signal
	clock  retryClock
}

type retryClock interface {
	After(d time.Duration) <-chan time.Time
}

func NewGuard() *Guard {
	return &Guard{pids: map[int]int{}, proc: "/proc", again: make(chan struct{}, 1)}
}

func (g *Guard) Start(cmd *exec.Cmd) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sealed {
		return 0, errors.New("the task process scope has been sealed")
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	g.hold(pid)
	return pid, nil
}

func (g *Guard) hold(pid int) {
	g.pids[pid]++
}

func (g *Guard) Done(pid int) {
	g.mu.Lock()
	if g.pids[pid]--; g.pids[pid] <= 0 {
		delete(g.pids, pid)
	}
	g.mu.Unlock()
	select {
	case g.again <- struct{}{}:
	default:
	}
}

func (g *Guard) Starter() procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		pid, err := g.Start(cmd)
		if err != nil {
			return nil, err
		}
		return func() { g.Done(pid) }, nil
	}
}

package launcher

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const freezeSettle = time.Second

func (m *manager) freeze(command shimwire.LauncherFreeze) shimwire.LauncherFreezeResult {
	if err := command.Validate(); err != nil {
		return shimwire.LauncherFreezeResult{ID: command.ID, Error: err.Error()}
	}
	active := m.running(command.Generation)
	if active == nil {
		return shimwire.LauncherFreezeResult{ID: command.ID, Error: fmt.Sprintf("generation %d is not running", command.Generation)}
	}
	if err := m.freezeChild(active, time.Duration(command.BoundMs)*time.Millisecond); err != nil {
		return shimwire.LauncherFreezeResult{ID: command.ID, Error: err.Error()}
	}
	return shimwire.LauncherFreezeResult{ID: command.ID, OK: true}
}

func (m *manager) thaw(command shimwire.LauncherThaw) shimwire.LauncherFreezeResult {
	if err := command.Validate(); err != nil {
		return shimwire.LauncherFreezeResult{ID: command.ID, Error: err.Error()}
	}
	if active := m.running(command.Generation); active != nil {
		if err := m.thawChild(active, 0, "the daemon thawed it"); err != nil {
			return shimwire.LauncherFreezeResult{ID: command.ID, Error: err.Error()}
		}
	}
	return shimwire.LauncherFreezeResult{ID: command.ID, OK: true}
}

func (m *manager) running(generation uint64) *child {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil || m.child.generation != generation {
		return nil
	}
	return m.child
}

func (m *manager) freezeChild(active *child, bound time.Duration) error {
	active.freezeMu.Lock()
	defer active.freezeMu.Unlock()
	if active.stopping || active.exited() {
		return nil
	}
	if err := m.stopTree(active); err != nil {
		if active.thawAt == nil {
			err = errors.Join(err, m.signalTree(active, syscall.SIGCONT))
		}
		return fmt.Errorf("freeze generation %d of role %s: %w", active.generation, m.role, err)
	}
	if active.thawAt != nil {
		active.thawAt.Stop()
	}
	active.freezes++
	freeze := active.freezes
	active.thawAt = time.AfterFunc(bound, func() {
		if err := m.thawChild(active, freeze, fmt.Sprintf("its bound of %s passed with no thaw or stop", bound)); err != nil {
			m.logf("launcher: %v", err)
		}
	})
	m.logf("launcher: generation %d of role %s is frozen until a thaw, its stop, the end of this daemon connection or %s from now",
		active.generation, m.role, bound)
	return nil
}

func (m *manager) thawChild(active *child, freeze uint64, why string) error {
	active.freezeMu.Lock()
	defer active.freezeMu.Unlock()
	if active.thawAt == nil || freeze != 0 && active.freezes != freeze {
		return nil
	}
	active.thawAt.Stop()
	active.thawAt = nil
	m.logf("launcher: generation %d of role %s thaws: %s", active.generation, m.role, why)
	if err := m.signalTree(active, syscall.SIGCONT); err != nil {
		return fmt.Errorf("thaw generation %d of role %s: %w", active.generation, m.role, err)
	}
	return nil
}

func (m *manager) thawForStop(active *child) error {
	active.freezeMu.Lock()
	defer active.freezeMu.Unlock()
	active.stopping = true
	if active.thawAt == nil {
		return nil
	}
	active.thawAt.Stop()
	active.thawAt = nil
	m.logf("launcher: generation %d of role %s is frozen at its stop: its processes take the SIGTERM as they continue", active.generation, m.role)
	return errors.Join(m.signalTree(active, syscall.SIGTERM), m.signalTree(active, syscall.SIGCONT))
}

func (m *manager) thawOnLoss() {
	m.mu.Lock()
	active := m.child
	m.mu.Unlock()
	if active == nil {
		return
	}
	if err := m.thawChild(active, 0, "the daemon connection that could freeze it ended"); err != nil {
		m.logf("launcher: %v", err)
	}
}

func (c *child) exited() bool {
	if c.done == nil {
		return false
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (m *manager) signalTree(active *child, sig syscall.Signal) error {
	switch {
	case active.process == nil:
		return nil
	case m.namespaced:
		return m.signalRoleTree(active, sig)
	case m.cfg.ReapOrphans:
		return m.guard.signalBelow(sig)
	}
	return m.signalling()(active.pid, sig)
}

func (m *manager) stopTree(active *child) error {
	if active.process == nil {
		return nil
	}
	settled := time.Now().Add(freezeSettle)
	for {
		if err := m.signalTree(active, syscall.SIGSTOP); err != nil {
			return err
		}
		running, err := m.unstoppedOfTree(active)
		if err != nil {
			return err
		}
		if len(running) == 0 {
			return nil
		}
		if !time.Now().Before(settled) {
			return fmt.Errorf("processes %v did not stop within %s", running, freezeSettle)
		}
		time.Sleep(time.Millisecond)
	}
}

func (m *manager) unstoppedOfTree(active *child) ([]int, error) {
	switch {
	case m.namespaced:
		return m.unstoppedRoleTree(active)
	case m.cfg.ReapOrphans:
		return m.guard.unstoppedBelow()
	}
	if m.signal != nil {
		return nil, nil
	}
	pids, err := procPIDs("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the role's processes: %w", err)
	}
	self, everything := os.Getpid(), os.Getpid() == 1
	var running []int
	for _, pid := range pids {
		state, _, group, _, ok, err := readStat("/proc", pid)
		if err != nil {
			return nil, err
		}
		if !ok || pid == self || !everything && group != active.pid {
			continue
		}
		if !stoppedState(state) && !exitedState(state) {
			running = append(running, pid)
		}
	}
	return running, nil
}

func stoppedState(state string) bool { return state == "T" || state == "t" }

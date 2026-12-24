package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func signalGeneration(pid int, sig syscall.Signal) error {
	target := -pid
	if os.Getpid() == 1 {
		target = -1
	}
	if f := fault.ProcKillError(syscall.Kill(target, sig)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("signal role processes: %w", f.Err)
	}
	return nil
}

func procPIDs(root string) ([]int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

type namespaceProcesses struct {
	pids   []int
	spared map[int]bool
	others []int
}

func listNamespace(root string, held []int) (namespaceProcesses, error) {
	pids, err := procPIDs(root)
	if err != nil {
		return namespaceProcesses{}, err
	}
	listed := namespaceProcesses{pids: pids, spared: make(map[int]bool, len(held))}
	for _, pid := range held {
		listed.spared[pid] = true
	}
	if len(held) == 0 {
		for _, pid := range pids {
			if pid > 1 {
				listed.others = append(listed.others, pid)
			}
		}
		return listed, nil
	}
	parent := make(map[int]int, len(pids))
	for _, pid := range pids {
		_, ppid, pgid, ok := statStateParentAndGroup(root, pid)
		if !ok {
			continue
		}
		parent[pid] = ppid
		if listed.spared[pgid] {
			listed.spared[pid] = true
		}
	}
	for _, pid := range pids {
		for ancestor, steps := parent[pid], 0; ancestor > 1 && steps < len(pids); ancestor, steps = parent[ancestor], steps+1 {
			if listed.spared[ancestor] {
				listed.spared[pid] = true
				break
			}
		}
	}
	for _, pid := range pids {
		if _, read := parent[pid]; read && pid > 1 && !listed.spared[pid] {
			listed.others = append(listed.others, pid)
		}
	}
	return listed, nil
}

func statStateParentAndGroup(root string, pid int) (state string, ppid, pgid int, ok bool) {
	stat, err := os.ReadFile(root + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, 0, false
	}
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		return "", 0, 0, false
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 3 {
		return "", 0, 0, false
	}
	ppid, errParent := strconv.Atoi(fields[1])
	pgid, errGroup := strconv.Atoi(fields[2])
	return fields[0], ppid, pgid, errParent == nil && errGroup == nil
}

func exitedState(state string) bool { return state == "Z" || state == "X" }

func liveTask(root string, pid int, leader string) int {
	if !exitedState(leader) {
		return pid
	}
	tasks := root + "/" + strconv.Itoa(pid) + "/task"
	entries, err := os.ReadDir(tasks)
	if err != nil {
		return 0
	}
	for _, entry := range entries {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil || tid == pid {
			continue
		}
		if state, _, _, ok := statStateParentAndGroup(tasks, tid); ok && !exitedState(state) {
			return tid
		}
	}
	return 0
}

type pidGuard struct {
	mu              sync.Mutex
	pids            map[int]bool
	server          map[int]bool
	actorActivation func() (string, error)
	actorStop       actorStopGate
}

func (g *pidGuard) start(cmd *exec.Cmd) (int, error) {
	return g.record(cmd, false)
}

func (g *pidGuard) startServer(cmd *exec.Cmd) (int, error) {
	return g.record(cmd, true)
}

func (g *pidGuard) record(cmd *exec.Cmd, server bool) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.spawnActorProcess(cmd.Start); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	if g.pids == nil {
		g.pids = map[int]bool{}
	}
	g.pids[pid] = true
	if server {
		if g.server == nil {
			g.server = map[int]bool{}
		}
		g.server[pid] = true
	}
	return pid, nil
}

func (g *pidGuard) done(pid int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.pids, pid)
	delete(g.server, pid)
}

func (g *pidGuard) starter() procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		pid, err := g.start(cmd)
		if err != nil {
			return nil, err
		}
		return func() { g.done(pid) }, nil
	}
}

func (g *pidGuard) held() []int {
	pids := make([]int, 0, len(g.pids))
	for pid := range g.pids {
		pids = append(pids, pid)
	}
	return pids
}

func (g *pidGuard) trees() []int {
	var pids []int
	for pid := range g.pids {
		if !g.server[pid] {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (g *pidGuard) servers() []int {
	var pids []int
	for pid := range g.server {
		pids = append(pids, pid)
	}
	return pids
}

func (g *pidGuard) reap() (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.held()
	listed, err := listNamespace("/proc", held)
	if err != nil {
		return false, fmt.Errorf("list role namespace processes: %w", err)
	}
	return reapListed(listed.pids, held, listed.spared)
}

func (g *pidGuard) reapOrphans(skip ...int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, err := reapNamespace(append(g.held(), skip...)...)
	return err
}

func (g *pidGuard) signalNamespace(sig syscall.Signal) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.held()
	if len(held) == 0 {
		return signalGeneration(0, sig)
	}
	listed, err := listNamespace("/proc", held)
	if err != nil {
		return fmt.Errorf("list role namespace processes: %w", err)
	}
	return signalEach(listed.others, sig, syscall.Kill)
}

func signalEach(pids []int, sig syscall.Signal, kill func(int, syscall.Signal) error) error {
	for _, pid := range pids {
		if f := fault.ProcSignalEachError(kill(pid, sig)); f != nil && f.Class != fault.Gone {
			return fmt.Errorf("signal role process %d: %w", pid, f.Err)
		}
	}
	return nil
}

func reapNamespace(skip ...int) (bool, error) {
	pids, err := procPIDs("/proc")
	if err != nil {
		return false, fmt.Errorf("list role namespace processes: %w", err)
	}
	return reapListed(pids, skip, nil)
}

func reapListed(pids, skip []int, uncounted map[int]bool) (bool, error) {
	remaining := false
	for _, pid := range pids {
		if pid <= 1 || slices.Contains(skip, pid) {
			continue
		}
		reaped, err := syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
		if f := fault.ProcWaitError(err); f != nil && f.Class != fault.Gone {
			return false, fmt.Errorf("reap role process %d: %w", pid, f.Err)
		}
		remaining = remaining || (reaped != pid && !uncounted[pid])
	}
	return remaining, nil
}

func reapOrphans(ctx context.Context, signals <-chan os.Signal, managers []*manager, guard *pidGuard) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
			var skip []int
			for _, m := range managers {
				m.mu.Lock()
				if m.child != nil {
					skip = append(skip, m.child.pid)
				}
			}
			err := guard.reapOrphans(skip...)
			for _, m := range managers {
				m.mu.Unlock()
			}
			switch {
			case err == nil:
			case !managers[0].namespaced:
				panic(err)
			default:
				managers[0].log.linef("launcher: %v", err)
			}
		}
	}
}

const namespaceReapPoll = 10 * time.Millisecond

func (m *manager) cleanExitedGeneration() {
	if os.Getpid() != 1 {
		return
	}
	if err := m.guard.signalNamespace(syscall.SIGTERM); err != nil {
		panic(err)
	}
	deadline := time.Now().Add(m.cfg.StopGrace)
	for {
		remaining, err := m.guard.reap()
		if err != nil {
			panic(err)
		}
		if !remaining {
			return
		}
		if !time.Now().Before(deadline) {
			if err := m.guard.signalNamespace(syscall.SIGKILL); err != nil {
				panic(err)
			}
		}
		time.Sleep(namespaceReapPoll)
	}
}

func (m *manager) signalChild(active *child, sig syscall.Signal) error {
	if !m.namespaced {
		return signalGeneration(active.pid, sig)
	}
	if f := fault.ProcHandleSignalError(active.process.Signal(sig)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("signal role %s: %w", m.role, f.Err)
	}
	return nil
}

func (m *manager) endGeneration(active *child, grace time.Duration) error {
	m.mu.Lock()
	if active.stopBy.IsZero() {
		active.stopBy = time.Now().Add(grace)
	}
	frozen := m.freezeRequested
	m.mu.Unlock()
	if active.group != nil && frozen {
		if err := active.group.kill(); err != nil {
			return err
		}
		select {
		case <-active.done:
			return active.freezerErr
		case <-time.After(grace):
			return fmt.Errorf("end frozen role %s: cgroup did not empty within %s", m.role, grace)
		}
	}
	if err := m.signalChild(active, syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case <-active.done:
		return active.freezerErr
	case <-time.After(grace):
	}
	var swept error
	if err := active.sweep(); err != nil {
		swept = fmt.Errorf("end role %s: %w", m.role, err)
	}
	if err := m.signalChild(active, syscall.SIGKILL); err != nil {
		return errors.Join(swept, err)
	}
	<-active.done
	return errors.Join(swept, active.freezerErr)
}

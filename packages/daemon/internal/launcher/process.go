package launcher

import (
	"cmp"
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

func signalEverything(sig syscall.Signal) error {
	if f := fault.ProcKillError(syscall.Kill(-1, sig)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("signal role processes: %w", f.Err)
	}
	return nil
}

func signalGeneration(pid int, sig syscall.Signal) error {
	if pid == 0 {
		return errors.New("signal role processes: no process of the role is named, and process group 0 is the launcher's own")
	}
	if os.Getpid() == 1 {
		return signalEverything(sig)
	}
	if f := fault.ProcKillError(syscall.Kill(-pid, sig)); f != nil && f.Class != fault.Gone {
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
	for _, entry := range fault.ProcEntries(entries) {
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

func listNamespace(root string, held []int, around func(read func() ([]int, error)) ([]int, error)) (namespaceProcesses, error) {
	var pids []int
	var err error
	if around == nil {
		pids, err = procPIDs(root)
	} else {
		pids, err = around(func() ([]int, error) { return procPIDs(root) })
	}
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
	state, ppid, pgid, _, ok, _ = readStat(root, pid)
	return state, ppid, pgid, ok
}

// readStat also gives the start time of the process, by which it differs from every other one that
// had or gets the same number. It is 0 where the kernel names none.
func readStat(root string, pid int) (state string, ppid, pgid int, start uint64, ok bool, err error) {
	stat, err := os.ReadFile(root + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, 0, 0, false, unlessGone(pid, err)
	}
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		return "", 0, 0, 0, false, nil
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 3 {
		return "", 0, 0, 0, false, nil
	}
	if len(fields) > 19 {
		start, _ = strconv.ParseUint(fields[19], 10, 64)
	}
	ppid, errParent := strconv.Atoi(fields[1])
	pgid, errGroup := strconv.Atoi(fields[2])
	return fields[0], ppid, pgid, start, errParent == nil && errGroup == nil, nil
}

func unlessGone(pid int, err error) error {
	if f := fault.ProcError(fault.ProcAlive, err); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("read process %d: %w", pid, f.Err)
	}
	return nil
}

func exitedState(state string) bool { return state == "Z" || state == "X" }

func liveTask(root string, pid int, leader string) int {
	task, _ := readLiveTask(root, pid, leader)
	return task
}

func readLiveTask(root string, pid int, leader string) (int, error) {
	if !exitedState(leader) {
		return pid, nil
	}
	tasks := root + "/" + strconv.Itoa(pid) + "/task"
	entries, err := os.ReadDir(tasks)
	if err != nil {
		return 0, unlessGone(pid, err)
	}
	var unread error
	for _, entry := range entries {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil || tid == pid {
			continue
		}
		state, _, _, _, ok, err := readStat(tasks, tid)
		if ok && !exitedState(state) {
			return tid, nil
		}
		unread = cmp.Or(unread, err)
	}
	return 0, unread
}

type pidGuard struct {
	mu            sync.Mutex
	pids          map[int]bool
	server        map[int]bool
	aroundListing func(read func() ([]int, error)) ([]int, error)
	// run are the commands of the run. The rest the launcher has started for itself.
	run map[int]bool
	// began is the start time of each process.
	began map[int]uint64
}

func (g *pidGuard) start(cmd *exec.Cmd) (int, error) {
	return g.record(cmd, nil)
}

func (g *pidGuard) startServer(cmd *exec.Cmd) (int, error) {
	return g.record(cmd, &g.server)
}

func (g *pidGuard) startOfRun(cmd *exec.Cmd) (int, error) {
	return g.record(cmd, &g.run)
}

// record starts a command, which takes as long as the disk needs to give the program. The whole
// launcher can stand still for that time, not only what waits for g.mu: Go starts a program with
// vfork, and the next garbage collection waits for that thread. The end of an agent is then late by
// that time. The daemon gets no answer, takes the agent as still there and asks again.
func (g *pidGuard) record(cmd *exec.Cmd, kind *map[int]bool) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	if g.pids == nil {
		g.pids = map[int]bool{}
	}
	if g.began == nil {
		g.began = map[int]uint64{}
	}
	g.pids[pid] = true
	_, _, _, g.began[pid], _, _ = readStat("/proc", pid)
	if err := auxiliarySession(pid); err != nil {
		delete(g.pids, pid)
		delete(g.began, pid)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return 0, fmt.Errorf("register the launcher's process %d: %w", pid, err)
	}
	if kind != nil {
		if *kind == nil {
			*kind = map[int]bool{}
		}
		(*kind)[pid] = true
	}
	return pid, nil
}

func (g *pidGuard) done(pid int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.pids, pid)
	delete(g.server, pid)
	delete(g.run, pid)
	delete(g.began, pid)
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
	listed, err := listNamespace("/proc", held, g.aroundListing)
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
		if os.Getpid() != 1 {
			return nil
		}
		return signalEverything(sig)
	}
	listed, err := listNamespace("/proc", held, g.aroundListing)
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

// takeOrphans takes away each dead child that nothing else waits for.
func takeOrphans(managers []*manager, guard *pidGuard) error {
	var skip []int
	for _, m := range managers {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.child != nil {
			skip = append(skip, m.child.pid)
		}
	}
	return guard.reapOrphans(skip...)
}

// reapOrphans takes orphans away at each signal that a child has died. After an error it tries again by
// itself, because no other signal has to come.
func reapOrphans(ctx context.Context, signals <-chan os.Signal, managers []*manager, guard *pidGuard) {
	var again <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
		case <-again:
		}
		err := takeOrphans(managers, guard)
		switch {
		case err == nil:
			again = nil
			continue
		case again != nil: // The first error of the row is in the log.
		case managers[0].namespaced:
			managers[0].log.linef("launcher: %v", err)
		case os.Getpid() == 1:
			panic(err)
		default:
			managers[0].logf("launcher: %v", err)
		}
		again = time.After(roleEndRetry)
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

func (m *manager) signalling() func(int, syscall.Signal) error {
	if m.signal != nil {
		return m.signal
	}
	return signalGeneration
}

func (m *manager) signalChild(active *child, sig syscall.Signal) error {
	if active.process == nil {
		return nil
	}
	if active.isolated {
		return signalGroup(active.pid, sig)
	}
	if !m.namespaced && !m.cfg.ReapOrphans {
		return m.signalling()(active.pid, sig)
	}
	if f := fault.ProcHandleSignalError(active.process.Signal(sig)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("signal role %s: %w", m.role, f.Err)
	}
	return nil
}

// signalGroup signals the process group that pid leads, and never the PID 1 broadcast of
// signalGeneration: an isolated controller's stop reaches its shim's group and not the launcher's
// auxiliaries.
func signalGroup(pid int, sig syscall.Signal) error {
	if pid <= 1 {
		return fmt.Errorf("signal role processes: process %d leads no generation's process group", pid)
	}
	if f := fault.ProcKillError(syscall.Kill(-pid, sig)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("signal role processes: %w", f.Err)
	}
	return nil
}

// isolateShim puts a reporting controller's shim in a user namespace of its generation. Outside a
// microVM the shim also starts a POSIX session of its own, and only the container's first process,
// which drains its own PID namespace, runs one.
func (m *manager) isolateShim(attr *syscall.SysProcAttr) error {
	if m.cfg.isolateShim != nil {
		return m.cfg.isolateShim(attr)
	}
	if !m.cfg.MicroVM {
		if !m.cfg.firstProcess() {
			return errors.New("isolate the controller's shim: outside a microVM only the container's first process starts a reporting controller")
		}
		attr.Setsid, attr.Setpgid = true, false
	}
	if err := isolateControllerShim(attr, os.Getuid(), os.Getgid()); err != nil {
		return fmt.Errorf("isolate the controller's shim: %w", err)
	}
	return nil
}

var errRoleMayRun = errors.New("the launcher cannot yet tell that nothing of it still runs")

func (m *manager) endGeneration(active *child, grace time.Duration) error {
	m.mu.Lock()
	if active.stopBy.IsZero() {
		active.stopBy = time.Now().Add(grace)
	}
	endRun := active.endRun
	m.mu.Unlock()
	if endRun == nil {
		m.endRoleCommands(active.generation)
		if err := m.signalChild(active, syscall.SIGTERM); err != nil {
			return err
		}
	} else {
		// The end of the run also ends the program, its login and its commands. A slow disk can hold each
		// of them up, so the kill below waits for none.
		endRun()
		grace = 0
	}
	select {
	case <-active.done:
		return nil
	case <-time.After(grace):
	}
	var swept error
	if err := m.endScope(active.generation); err != nil {
		swept = fmt.Errorf("end role %s: %w", m.role, err)
		if m.cfg.ReapOrphans || active.unheld {
			return swept
		}
	}
	if err := m.signalChild(active, syscall.SIGKILL); err != nil {
		return errors.Join(swept, err)
	}
	select {
	case <-active.done:
		return swept
	case <-active.unproven:
	}
	select {
	case <-active.done:
		return swept
	default:
		unproven := fmt.Errorf("generation %d of role %s has exited, and %w; it looks again every %s",
			active.generation, m.role, errRoleMayRun, roleEndRetry)
		if swept != nil {
			return fmt.Errorf("%w: %w", unproven, swept)
		}
		return unproven
	}
}

package answerrunner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

const (
	// memoryWatchInterval is how often the runner checks its own cgroup.
	memoryWatchInterval = 500 * time.Millisecond
	// memoryWatchPause gives the kernel time to reclaim memory after a stop.
	memoryWatchPause = 2 * time.Second
)

// Option configures a runner before it starts accepting connections.
type Option func(*memoryWatch)

// WithMemoryWatch sets whether the runner watches its cgroup. The watch is on by default.
func WithMemoryWatch(enabled bool) Option {
	return func(w *memoryWatch) { w.enabled = enabled }
}

// memoryWatch stops at most one group per rise check, and only groups this runner started.
// Its clock, ticker, paths and signal call can be replaced without touching the host's memory.
type memoryWatch struct {
	enabled    bool
	proc       string
	cgroupRoot string
	logf       func(string, ...any)
	now        func() time.Time
	ticks      func(time.Duration) (<-chan time.Time, func())
	kill       func(int, syscall.Signal) error
	nextStop   time.Time

	mu     sync.Mutex
	groups map[int]*os.Process
}

// newMemoryWatch sets up the production watch. No cgroup files are read until it serves.
func newMemoryWatch(logf func(string, ...any)) *memoryWatch {
	return &memoryWatch{
		enabled: true, proc: "/proc", cgroupRoot: "/sys/fs/cgroup", logf: logf,
		now: time.Now, kill: syscall.Kill,
		ticks: func(interval time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(interval)
			return t.C, t.Stop
		},
		groups: make(map[int]*os.Process),
	}
}

// track adds a command's group and returns a function that forgets that command at its end.
func (w *memoryWatch) track(process *os.Process) func() {
	w.mu.Lock()
	w.groups[process.Pid] = process
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		if w.groups[process.Pid] == process {
			delete(w.groups, process.Pid)
		}
		w.mu.Unlock()
	}
}

// run checks memory on each tick and logs once if the watch is off or cannot read its inputs.
func (w *memoryWatch) run(ctx context.Context) {
	if !w.enabled {
		w.logf("memory watch: off reason=--memory-watch=false")
		return
	}
	group, err := ownCgroup(w.proc, w.cgroupRoot)
	if err != nil {
		w.logf("memory watch: off reason=%v", err)
		return
	}
	ticks, stop := w.ticks(memoryWatchInterval)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok || ctx.Err() != nil {
				return
			}
			if err := w.check(group); err != nil {
				w.logf("memory watch: off reason=%v", err)
				return
			}
		}
	}
}

// check reads the cgroup even during a pause. It scans processes only at or above the stop line.
func (w *memoryWatch) check(group string) error {
	use, limit, err := readWorkingSet(group)
	if err != nil {
		return err
	}
	// Subtracting the last tenth rounds the 90% line up without overflowing.
	if use < limit-limit/10 || w.now().Before(w.nextStop) {
		return nil
	}
	w.mu.Lock()
	if len(w.groups) == 0 {
		w.mu.Unlock()
		return nil
	}
	groups := maps.Clone(w.groups)
	w.mu.Unlock()
	pgid, rss, err := largestGroup(w.proc, groups)
	if err != nil || pgid == 0 {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// A command can finish while /proc is being read. Recheck the runner's registration.
	if w.groups[pgid] != groups[pgid] {
		return nil
	}
	// A group already gone (fault.ProcKillError's Gone) holds nothing left to stop, so its ESRCH
	// is not logged.
	if f := fault.ProcKillError(w.kill(-pgid, syscall.SIGKILL)); f != nil {
		if f.Class != fault.Gone {
			w.logf("memory watch: cannot stop group=%d rss_bytes=%d use_bytes=%d limit_bytes=%d: %v", pgid, rss, use, limit, f.Err)
		}
		return nil
	}
	delete(w.groups, pgid)
	w.nextStop = w.now().Add(memoryWatchPause)
	w.logf("memory watch: stopped group=%d rss_bytes=%d use_bytes=%d limit_bytes=%d", pgid, rss, use, limit)
	return nil
}

// ownCgroup resolves the unified cgroup of the runner, not the mount root or a child's cgroup.
func ownCgroup(proc, root string) (string, error) {
	path := filepath.Join(proc, "self", "cgroup")
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		if group, ok := strings.CutPrefix(line, "0::"); ok && filepath.IsAbs(group) {
			return filepath.Join(root, filepath.Clean(group)), nil
		}
	}
	return "", fmt.Errorf("no unified cgroup in %s", path)
}

// readWorkingSet subtracts reclaimable inactive file pages, as the kubelet does. It reports
// an unlimited cgroup and unreadable or invalid counters as reasons to stop the watch.
func readWorkingSet(group string) (use, limit uint64, err error) {
	limitPath := filepath.Join(group, "memory.max")
	body, err := os.ReadFile(limitPath)
	if err != nil {
		return 0, 0, err
	}
	value := strings.TrimSpace(string(body))
	if value == "max" {
		return 0, 0, errors.New("memory.max is max")
	}
	limit, err = strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s: %w", limitPath, err)
	}
	currentPath := filepath.Join(group, "memory.current")
	body, err = os.ReadFile(currentPath)
	if err != nil {
		return 0, 0, err
	}
	current, err := strconv.ParseUint(strings.TrimSpace(string(body)), 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s: %w", currentPath, err)
	}
	statPath := filepath.Join(group, "memory.stat")
	body, err = os.ReadFile(statPath)
	if err != nil {
		return 0, 0, err
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		if value, ok := strings.CutPrefix(line, "inactive_file "); ok {
			inactive, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return 0, 0, fmt.Errorf("read inactive_file in %s: %w", statPath, err)
			}
			return current - min(current, inactive), limit, nil
		}
	}
	return 0, 0, fmt.Errorf("no inactive_file in %s", statPath)
}

// largestGroup sums the resident bytes of each tracked process group. Processes can disappear
// between reads, and zombies have no resident memory. Ties go to the lower group ID.
func largestGroup(proc string, groups map[int]*os.Process) (pgid int, rss uint64, err error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return 0, 0, err
	}
	totals := make(map[int]uint64, len(groups))
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err != nil || pid <= 0 || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(proc, entry.Name())
		id := processGroup(dir)
		if _, ok := groups[id]; !ok {
			continue
		}
		if bytes, ok := residentMemory(dir); ok {
			totals[id] += bytes
		}
	}
	for id, total := range totals {
		if pgid == 0 || total > rss || total == rss && id < pgid {
			pgid, rss = id, total
		}
	}
	return pgid, rss, nil
}

// processGroup reads the pgrp field after the parenthesized command name in /proc/<pid>/stat.
func processGroup(dir string) int {
	body, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return 0
	}
	stat := string(body)
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 3 || fields[0] == "Z" || fields[0] == "X" {
		return 0
	}
	id, _ := strconv.Atoi(fields[2])
	return id
}

// residentMemory reads VmRSS, which Linux reports in KiB, and returns bytes.
func residentMemory(dir string) (uint64, bool) {
	body, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return 0, false
	}
	for line := range strings.SplitSeq(string(body), "\n") {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			fields := strings.Fields(value)
			if len(fields) == 2 && fields[1] == "kB" {
				kb, err := strconv.ParseUint(fields[0], 10, 54)
				return kb * 1024, err == nil
			}
		}
	}
	return 0, false
}

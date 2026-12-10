//go:build e2e

// The /proc reads of stale_plugin_background_live_test.go: a process's state, parent and start
// ticks, whether the process started at those ticks still runs, and the Oh My Pi process under a
// pane. Every live proof that drives real panes runs on Linux alone.
package daemon

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ---- processes -----------------------------------------------------------------------------------------

// procStat is the state letter and the start ticks of pid, from /proc/<pid>/stat, and whether it
// read. startTicks (localruntime_live_test.go) reads the ticks alone; the state is what tells a
// zombie from a process that runs.
func procStat(pid int) (string, uint64, bool) {
	state, _, ticks, ok := procStatParent(pid)
	return state, ticks, ok
}

// procStatParent is the state letter, the parent and the start ticks of pid, from
// /proc/<pid>/stat, and whether it read: the comm field may hold spaces and parentheses, so the
// fields are counted after its last `)`.
func procStatParent(pid int) (string, int, uint64, bool) {
	if pid <= 0 {
		return "", 0, 0, false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, 0, false
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return "", 0, 0, false
	}
	// After the comm, field 3 of the line (the state) is fields[0], the parent fields[1] and the
	// start ticks, field 22, fields[19].
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return "", 0, 0, false
	}
	parent, _ := strconv.Atoi(fields[1])
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return "", 0, 0, false
	}
	return fields[0], parent, ticks, true
}

// procRunning is whether pid is the process started at ticks and is no zombie.
func procRunning(pid int, ticks uint64) bool {
	state, started, ok := procStat(pid)
	return ok && state != "Z" && started == ticks
}

// ompUnder is the process under the pane process panePID that runs the Oh My Pi binary omp (its
// /proc/<pid>/exe), and that process's start ticks; 0 where none runs.
func ompUnder(omp string, panePID int) (int, uint64) {
	real, err := filepath.EvalSymlinks(omp)
	if err != nil {
		return 0, 0
	}
	children := map[int][]int{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if _, parent, _, ok := procStatParent(pid); ok {
			children[parent] = append(children[parent], pid)
		}
	}
	queue := []int{panePID}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil && exe == real {
			_, ticks, _ := procStat(pid)
			return pid, ticks
		}
		queue = append(queue, children[pid]...)
	}
	return 0, 0
}

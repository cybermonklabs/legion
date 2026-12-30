package agentsession

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ProcessAncestry reads this process's ancestors from /proc: each one's parent and comm from
// /proc/<pid>/stat and its executable from /proc/<pid>/exe.
func ProcessAncestry() ([]Process, error) {
	return ancestryOf(os.Getppid())
}

func ancestryOf(pid int) ([]Process, error) {
	return walk(pid, readProc)
}

func readProc(pid int) (Process, int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return Process{}, 0, err
	}
	stat := string(data)
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open || end+2 > len(stat) {
		return Process{}, 0, fmt.Errorf("/proc/%d/stat has no comm", pid)
	}
	fields := strings.Fields(stat[end+2:])
	if len(fields) < 2 {
		return Process{}, 0, fmt.Errorf("/proc/%d/stat has %d fields after its comm", pid, len(fields))
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return Process{}, 0, fmt.Errorf("/proc/%d/stat names the parent %q: %w", pid, fields[1], err)
	}
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	return Process{PID: pid, Comm: stat[open+1 : end], Exe: exe}, parent, nil
}

package agentsession

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ProcessAncestry reads this process's ancestors from /proc: each one's parent and comm from
// /proc/<pid>/stat and its executable from /proc/<pid>/exe. The walk starts at the parent that
// /proc/self/stat names, not at os.Getppid: a process in a PID namespace of its own under the /proc
// of an outer namespace, as in Codex's Linux sandbox, gets from os.Getppid its parent's id in its
// own namespace, which that /proc does not hold or holds for another process.
func ProcessAncestry() ([]Process, error) {
	_, parent, err := readStat("self")
	if err != nil {
		return nil, err
	}
	return walk(parent, readProc)
}

func readProc(pid int) (Process, int, error) {
	p, parent, err := readStat(strconv.Itoa(pid))
	if err != nil {
		return Process{}, 0, err
	}
	p.PID = pid
	p.Exe, _ = os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	return p, parent, nil
}

func readStat(name string) (Process, int, error) {
	data, err := os.ReadFile("/proc/" + name + "/stat")
	if err != nil {
		return Process{}, 0, err
	}
	stat := string(data)
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open || end+2 > len(stat) {
		return Process{}, 0, fmt.Errorf("/proc/%s/stat has no comm", name)
	}
	fields := strings.Fields(stat[end+2:])
	if len(fields) < 2 {
		return Process{}, 0, fmt.Errorf("/proc/%s/stat has %d fields after its comm", name, len(fields))
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return Process{}, 0, fmt.Errorf("/proc/%s/stat names the parent %q: %w", name, fields[1], err)
	}
	return Process{Comm: stat[open+1 : end]}, parent, nil
}

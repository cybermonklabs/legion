package agentsession

import (
	"fmt"
	"strconv"
	"strings"
)

// procfs reads the files of /proc that the Linux ancestry reads, by their full paths.
type procfs interface {
	ReadFile(name string) ([]byte, error)
	Readlink(name string) (string, error)
}

func procAncestry(fs procfs) ([]Process, error) {
	_, parent, err := readStat(fs, "self")
	if err != nil {
		return nil, err
	}
	chain, err := walk(parent, func(pid int) (Process, int, error) {
		p, parent, err := readStat(fs, strconv.Itoa(pid))
		if err != nil {
			return Process{}, 0, err
		}
		p.PID = pid
		p.Exe, _ = fs.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		return p, parent, nil
	})
	if nested := nestedNamespace(fs); nested != nil {
		if err != nil {
			return chain, fmt.Errorf("%w; %w", nested, err)
		}
		return chain, nested
	}
	return chain, err
}

// nestedNamespace reads NSpid in /proc/self/status, which names this process's id in each PID
// namespace from the one /proc shows down to its own. A status with no NSpid line, as before Linux
// 4.1 and under gVisor, shows no nesting.
func nestedNamespace(fs procfs) error {
	status, err := fs.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("/proc/self/status, which says whether this process runs in a nested PID namespace, could not be read: %w", err)
	}
	for line := range strings.Lines(string(status)) {
		if ids, ok := strings.CutPrefix(line, "NSpid:"); ok {
			if ids := strings.Fields(ids); len(ids) > 1 {
				return fmt.Errorf("%w: /proc/self/status gives NSpid %s", ErrNestedPIDNamespace, strings.Join(ids, " "))
			}
			return nil
		}
	}
	return nil
}

func readStat(fs procfs, name string) (Process, int, error) {
	data, err := fs.ReadFile("/proc/" + name + "/stat")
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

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
	return walk(parent, func(pid int) (Process, int, error) {
		p, parent, err := readStat(fs, strconv.Itoa(pid))
		if err != nil {
			return Process{}, 0, err
		}
		p.PID = pid
		p.Exe, _ = fs.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		return p, parent, nil
	})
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

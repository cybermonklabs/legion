package process

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// StatAfterComm reads /proc/<pid>/stat: `<pid> (<comm>) <state> <ppid> ...`. The comm can hold
// spaces and parentheses, so the fields are those after its last ")". The returned fields start
// with state (kernel field 3); parent, process group and session are indices 1, 2 and 3.
func StatAfterComm(proc string, pid int) (fields []string, comm string, err error) {
	data, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil, "", err
	}
	line := strings.TrimSpace(string(data))
	open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 0 || end < open {
		return nil, "", fmt.Errorf("%s/%d/stat holds no (comm): %q", proc, pid, line)
	}
	return strings.Fields(line[end+1:]), line[open+1 : end], nil
}

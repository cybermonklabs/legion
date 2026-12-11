package registry

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ProcessStart names a process's start relative to the kernel boot.
func ProcessStart(pid int) (string, error) {
	start, _, err := readProcessStart(pid)
	return start, err
}

func processMatches(pid int, want string) bool {
	start, live, err := readProcessStart(pid)
	return err == nil && live && start == want
}

func readProcessStart(pid int) (string, bool, error) {
	if pid <= 0 {
		return "", false, fmt.Errorf("invalid pid %d", pid)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", false, fmt.Errorf("read boot id: %w", err)
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false, fmt.Errorf("read process %d start: %w", pid, err)
	}
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		return "", false, fmt.Errorf("process %d has malformed stat", pid)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) <= 19 {
		return "", false, fmt.Errorf("process %d stat has no start time", pid)
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", false, fmt.Errorf("process %d start time: %w", pid, err)
	}
	return "linux:" + strings.TrimSpace(string(boot)) + ":" + fields[19], fields[0] != "Z" && fields[0] != "X" && fields[0] != "x", nil
}

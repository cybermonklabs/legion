package claudebridge

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

// processLives answers whether the process pid still runs with the start identity start
// (processStart). It is gone only where /proc has no process pid, has one of another identity (the
// pid reused later in this boot, or a boot other than the one start names), or shows it exited and
// not yet reaped: such a process runs nothing and writes nothing more, and where its parent died
// first, a PID 1 that reaps no orphan keeps it so for good. ESRCH from the read of its stat is no
// process pid too: the kernel answers it where the process is reaped between the open and the read.
// Any other failure to read it leaves that unknown (err).
func (cfg Config) processLives(pid int, start string) (bool, error) {
	boot, err := cfg.bootID()
	if err != nil {
		return false, err
	}
	stat, err := cfg.procFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if fault.ProcError(fault.ProcAlive, err).Class == fault.Gone {
			return false, nil
		}
		return false, err
	}
	ticks, err := startTicks(pid, stat)
	if err != nil {
		return false, err
	}
	return boot+":"+ticks == start && !exited(stat), nil
}

// exited is whether stat, a /proc/<pid>/stat that startTicks read, shows a process that has exited
// and that its parent has not reaped: state Z, or X while it is being reaped.
func exited(stat []byte) bool {
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X" || fields[0] == "x")
}

// processStart is the start identity of process pid: the boot's id and the process's start time
// in clock ticks since boot (/proc/<pid>/stat field 22). Two processes of one boot can start at
// the same tick, but not with the same pid, so the pid and this identity name one process.
func (cfg Config) processStart(pid int) (string, error) {
	boot, err := cfg.bootID()
	if err != nil {
		return "", err
	}
	stat, err := cfg.procFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	ticks, err := startTicks(pid, stat)
	if err != nil {
		return "", err
	}
	return boot + ":" + ticks, nil
}

func (cfg Config) bootID() (string, error) {
	boot, err := cfg.procFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(boot))
	if id == "" {
		return "", errors.New("/proc/sys/kernel/random/boot_id is empty")
	}
	return id, nil
}

func (cfg Config) procFile(path string) ([]byte, error) {
	if cfg.readProc != nil {
		return cfg.readProc(path)
	}
	return os.ReadFile(path)
}

// startTicks is field 22 of stat, process pid's /proc/<pid>/stat. The command name, field 2, is
// in parentheses and may hold spaces; the fields after the last ')' are space-separated, the
// state (field 3) first.
func startTicks(pid int, stat []byte) (string, error) {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return "", fmt.Errorf("/proc/%d/stat has no command name", pid)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("/proc/%d/stat has %d fields after its command name", pid, len(fields))
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", fmt.Errorf("/proc/%d/stat has start time %q: %w", pid, fields[19], err)
	}
	return fields[19], nil
}

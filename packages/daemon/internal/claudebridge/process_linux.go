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

func exited(stat []byte) bool {
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X" || fields[0] == "x")
}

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

package claudebridge

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

func (cfg Config) processLives(pid int, start string) (bool, error) {
	live, err := cfg.processStart(pid)
	if errors.Is(err, unix.EIO) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return live == start, nil
}

func (cfg Config) processStart(pid int) (string, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", fmt.Errorf("read the start of process %d: %w", pid, err)
	}
	start := proc.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", start.Sec, start.Usec), nil
}

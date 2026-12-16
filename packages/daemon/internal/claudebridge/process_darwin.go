package claudebridge

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// processLives answers whether the process pid still runs with the start identity start
// (processStart). It is gone only where the kernel holds no process pid, whose sysctl answers no
// record, which x/sys reads as EIO (bsd/kern/kern_sysctl.c, sysctl_prochandle), or holds one of
// another start: the pid reused. Any other failure to read it leaves that unknown (err).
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

// processStart is the start identity of process pid: the wall-clock time of its fork, to the
// microsecond, which exec keeps and nothing changes later (p_start, bsd/kern/kern_fork.c), as
// sysctl kern.proc.pid answers it (p_starttime). The pid and that time name one process, across
// boots too. kern.boottime is no part of it: XNU moves it at each set of the clock
// (osfmk/kern/clock.c, clock_set_calendar_microtime), so a process that still runs would read as
// another.
func (cfg Config) processStart(pid int) (string, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", fmt.Errorf("read the start of process %d: %w", pid, err)
	}
	start := proc.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", start.Sec, start.Usec), nil
}

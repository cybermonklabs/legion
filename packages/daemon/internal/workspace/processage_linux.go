package workspace

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"golang.org/x/sys/unix"
)

// procTicksPerSecond is USER_HZ, the unit of the start times in /proc, which Linux fixes at 100.
const procTicksPerSecond = 100

// processAge says how long ago the process pid started, if /proc and the clock tell it.
func processAge(pid int) (time.Duration, bool) {
	ticks, err := memoryguard.ReadStartTime("/proc", pid)
	if err != nil {
		return 0, false
	}
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &now); err != nil {
		return 0, false
	}
	return time.Duration(now.Nano()) - time.Duration(ticks)*(time.Second/procTicksPerSecond), true
}

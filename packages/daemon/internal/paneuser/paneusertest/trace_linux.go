//go:build linux

package paneusertest

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func processStart() (int64, error) {
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(StateOf(stat))
	if len(fields) < 20 {
		return 0, fmt.Errorf("/proc/self/stat has %d fields after its name, want 20 or more", len(fields))
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("/proc/self/stat's start time %q: %w", fields[19], err)
	}
	var boot, mono unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &boot); err != nil {
		return 0, err
	}
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &mono); err != nil {
		return 0, err
	}
	return ticks*int64(time.Second/clockTicks) - (boot.Nano() - mono.Nano()), nil
}

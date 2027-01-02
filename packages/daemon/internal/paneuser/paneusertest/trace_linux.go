//go:build linux

package paneusertest

import (
	"fmt"
	"os"
	"path/filepath"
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

// SchedStat sums, over every thread of this process, the time it ran on a processor and the time it
// waited to run, from /proc/self/task/*/schedstat, in nanoseconds.
func SchedStat() (run, wait int64, err error) {
	stats, err := filepath.Glob("/proc/self/task/*/schedstat")
	if err != nil {
		return 0, 0, err
	}
	for _, path := range stats {
		read, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		fields := strings.Fields(string(read))
		if len(fields) < 2 {
			return 0, 0, fmt.Errorf("%s holds %q, want its run and wait times", path, read)
		}
		ran, runErr := strconv.ParseInt(fields[0], 10, 64)
		waited, waitErr := strconv.ParseInt(fields[1], 10, 64)
		if runErr != nil || waitErr != nil {
			return 0, 0, fmt.Errorf("%s holds %q, want two numbers", path, read)
		}
		run += ran
		wait += waited
	}
	return run, wait, nil
}

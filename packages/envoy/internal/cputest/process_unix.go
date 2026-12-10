//go:build unix

package cputest

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// thread is the CPU time, user and system, of the OS thread the calling goroutine runs on
// (clock_gettime(CLOCK_THREAD_CPUTIME_ID)); a caller that reads it twice and subtracts holds the
// goroutine on that thread between the readings (OnThread).
func thread() time.Duration {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &now); err != nil {
		panic(fmt.Sprintf("clock_gettime(CLOCK_THREAD_CPUTIME_ID): %v", err))
	}
	return time.Duration(now.Nano())
}

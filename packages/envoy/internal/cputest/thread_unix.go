//go:build unix

package cputest

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

func thread() time.Duration {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &now); err != nil {
		panic(fmt.Sprintf("clock_gettime(CLOCK_THREAD_CPUTIME_ID): %v", err))
	}
	return time.Duration(now.Nano())
}

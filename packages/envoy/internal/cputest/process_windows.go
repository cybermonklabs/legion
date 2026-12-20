//go:build windows

package cputest

import (
	"fmt"
	"time"

	"golang.org/x/sys/windows"
)

// Process is this process's total CPU time, user and system, since it started
// (GetProcessTimes on the current process, Windows' getrusage(RUSAGE_SELF)). It counts every
// goroutine, so a test that times one call by it runs no other measured work beside that call:
// such a test does not call t.Parallel, and go test starts a run's parallel tests only once every
// serial test of that run has ended, so none of them runs beside it. It is for a call whose work
// runs on goroutines of its own, which OnThread leaves out (the server's handler and the
// connection pool's, in priority_list_bound_test.go).
func Process() time.Duration {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exit, &kernel, &user); err != nil {
		panic(fmt.Sprintf("GetProcessTimes: %v", err))
	}
	return filetimeSpan(kernel) + filetimeSpan(user)
}

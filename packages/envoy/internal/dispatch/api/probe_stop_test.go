package api

// PROBE (scratch ref only, never for the pull request): how long each stop step of a test server
// takes, and every goroutine's stack while one has taken past two seconds.

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
)

var probeStopDumps sync.Mutex

// probeTimedStop runs step, prints its time to stderr under what, and dumps every goroutine's
// stack once if it is still running two seconds in.
func probeTimedStop(what string, step func()) {
	began := time.Now()
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			probeStopDumps.Lock()
			defer probeStopDumps.Unlock()
			buf := make([]byte, 64<<20)
			n := runtime.Stack(buf, true)
			fmt.Fprintf(os.Stderr, "PROBE-STOP-DUMP %s at %v:\n%s\nPROBE-STOP-DUMP-END\n", what, time.Since(began).Round(time.Millisecond), buf[:n])
		}
	}()
	step()
	close(done)
	fmt.Fprintf(os.Stderr, "PROBE-STOP %s took %v\n", what, time.Since(began).Round(time.Millisecond))
}

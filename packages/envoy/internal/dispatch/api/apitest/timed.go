package apitest

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"
)

var (
	timedMu sync.Mutex
	timed   = map[string][]time.Duration{}
)

func Timed(name string) func() {
	start := time.Now()
	return func() {
		timedMu.Lock()
		defer timedMu.Unlock()
		timed[name] = append(timed[name], time.Since(start))
	}
}

func PrintTimes() {
	timedMu.Lock()
	defer timedMu.Unlock()
	for name, all := range timed {
		slices.Sort(all)
		var sum time.Duration
		for _, one := range all {
			sum += one
		}
		fmt.Fprintf(os.Stderr, "STEP %-28s n=%4d sum=%7.2fs median=%6.0fms max=%6.0fms\n", name, len(all), sum.Seconds(), float64(all[len(all)/2].Microseconds())/1000, float64(all[len(all)-1].Microseconds())/1000)
	}
	var use syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &use)
	fmt.Fprintf(os.Stderr, "STEP cpu of the test binary: user %d s, system %d s\n", use.Utime.Sec, use.Stime.Sec)
}

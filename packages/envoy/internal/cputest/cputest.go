// Package cputest measures CPU time for tests that bound the cost of an operation. CPU time
// excludes time spent waiting for a core. Shared caches and clock frequency still affect CPU
// time on a busy machine, so growth checks sample each size more than once. This is an ordinary
// package because Go cannot share test-only code across packages.
//
// It reads two clocks. Process is the whole process's, every goroutine's and the garbage
// collector's. OnThread is the clock of the one OS thread a call runs on, which counts that call's
// goroutine alone. Growth compares the work of a call at two sizes on that thread clock.
package cputest

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Process is this process's total CPU time, user and system, since it started
// (getrusage(RUSAGE_SELF)). It counts every goroutine, so a test that times one call by it runs
// no other measured work beside that call: such a test does not call t.Parallel, and go test
// starts a run's parallel tests only once every serial test of that run has ended, so none of them
// runs beside it.
func Process() time.Duration {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		panic(fmt.Sprintf("getrusage(RUSAGE_SELF): %v", err))
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

// OnThread runs op with the calling goroutine locked to its OS thread and returns the CPU time,
// user and system, that thread spent while op ran (clock_gettime(CLOCK_THREAD_CPUTIME_ID)). It
// counts op's own goroutine alone. Every other goroutine runs on other threads and is left out:
// the garbage collector's mark workers, which mark the whole process's heap whenever a collection
// falls due during op, and whatever other work the process runs. The collector work the runtime
// does on op's own goroutine stays in: the mark assists its allocation is charged, the sweeping
// it pays for as it allocates, the sweep that finishes the last cycle when its allocation starts a
// collection, and the end of a mark phase that one of its assists completes. So does every page
// fault its allocation takes. op must do its work on its own goroutine: work it hands to another
// goroutine is not counted.
func OnThread(op func()) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start := thread()
	op()
	return thread() - start
}

// thread is the CPU time of the OS thread the calling goroutine runs on; a caller that reads it
// twice and subtracts holds the goroutine on that thread between the readings (OnThread).
func thread() time.Duration {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &now); err != nil {
		panic(fmt.Sprintf("clock_gettime(CLOCK_THREAD_CPUTIME_ID): %v", err))
	}
	return time.Duration(now.Nano())
}

// resolution and threadResolution are the smallest steps Process and the thread clock move in on
// this machine, each measured once (smallestStep). A Linux kernel moves them in steps far under a
// millisecond; gVisor moves both in whole ticks of 10 ms, so there a call shorter than 10 ms reads
// as 0 or 10 ms on either clock.
var (
	resolution       = sync.OnceValue(func() time.Duration { return smallestStep(Process) })
	threadResolution = sync.OnceValue(func() time.Duration {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		return smallestStep(thread)
	})
)

// smallestStep is the fewest nanoseconds between two readings of clock that differ, over
// resolutionSamples spins.
func smallestStep(clock func() time.Duration) time.Duration {
	var step time.Duration
	for range resolutionSamples {
		start := clock()
		next := clock()
		for next == start {
			next = clock()
		}
		if step == 0 || next-start < step {
			step = next - start
		}
	}
	return step
}

// resolutionSamples is how many changes of a clock smallestStep waits for. A sample that also
// counts another goroutine's CPU time reads a larger step, never a smaller one, so the smallest
// of a few is the clock's own step.
const resolutionSamples = 5

// windowSteps is the minimum number of clock steps MeasureThread accepts in a timed window.
// A reading can be off by one step at each end, so this keeps that error near 4% of the reading.
// A single call shorter than one step can read as zero or one whole step.
const windowSteps = 50

// MeasureThread returns the thread CPU time per run of an operation. prepare builds inputs
// outside the timed window and returns a function that runs them on the calling goroutine.
// MeasureThread increases the number of runs until the window spans at least windowSteps clock
// steps, then divides that window's time by its run count.
func MeasureThread(prepare func(runs int) (window func())) time.Duration {
	took, _ := measure(threadResolution(), func(runs int) (time.Duration, error) { // OnThread has no error to report
		return OnThread(prepare(runs)), nil
	})
	return took
}

func measure(resolution time.Duration, batch func(runs int) (time.Duration, error)) (time.Duration, error) {
	want := windowSteps * resolution
	for runs := 1; ; {
		took, err := batch(runs)
		if err != nil {
			return took / time.Duration(runs), err
		}
		if took >= want {
			return took / time.Duration(runs), nil
		}
		if took <= 0 {
			runs *= 10
			continue
		}
		// Aim a quarter past the window, so a run that takes a little longer than this one's
		// average still lands the next window past it.
		runs = max(runs*2, int(int64(runs)*int64(want)*5/(int64(took)*4))+1)
	}
}

// Growth is how many times the work of large grows over the work of small, where the input of
// large is scale times the input of small: about scale for work in proportion to the input, and
// about scale times scale for work for each pair of units. Each side is timed on the thread clock
// (MeasureThread), so its work is that of the goroutine that runs it, user and system, the page
// faults of its allocation among it. A wait for a core is not in it, nor the collector's mark
// workers, the work that a run hands to another goroutine or the work of another process that it
// waits for, such as a database server: a test of such a call bounds that work in another way, such
// as by the count of the statements that it sends to the server.
//
// small and large each build the input of one run, which is not the code under test, and return
// the run, which does its work on the calling goroutine. A run that changes its input, as a write
// into a document does, gets a fresh input from each call, and Again is the small or large of a run
// that changes nothing. A unit of small is scale runs of it and a unit of large one run, so that for
// work in proportion to the input the two windows last about as long, and a load of the machine
// that comes and goes reaches both alike. MeasureThread builds every run of a window before the
// window opens, and Growth collects the heap then (runtime.GC), so that neither window pays for the
// garbage of the other. Each side is measured samples times, the two in turn; a busy machine only
// adds to a side's time, so the least of each is its work. smallWork is the work of scale runs of
// small, and largeWork of one run of large.
func Growth(samples, scale int, small, large func() (run func())) (growth float64, smallWork, largeWork time.Duration) {
	var least [2]time.Duration
	for sample := range samples {
		for side, unit := range [2]struct {
			input func() func()
			runs  int
		}{{small, scale}, {large, 1}} {
			took := MeasureThread(func(units int) func() {
				runs := make([]func(), units*unit.runs)
				for index := range runs {
					runs[index] = unit.input()
				}
				runtime.GC()
				return func() {
					for _, run := range runs {
						run()
					}
				}
			})
			if sample == 0 || took < least[side] {
				least[side] = took
			}
		}
	}
	return float64(scale) * float64(least[1]) / float64(least[0]), least[0], least[1]
}

// Again is the small or large of Growth for run, a run that changes nothing that it reads: each
// run of a window is run itself.
func Again(run func()) func() func() {
	return func() func() { return run }
}

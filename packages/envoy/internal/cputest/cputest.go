// Package cputest reads thread CPU time for the tests in this module that time a call.
// A call's wall time counts every moment the scheduler leaves it off a core; CPU time leaves
// that out. A busy machine can still slow CPU work through shared caches and clock frequency,
// so growth comparisons sample each side more than once.
//
// The remaining callers time pmdoc's growth rows, the API's pathological-search saves and
// plain-form judgment bound, and specgraph's linear-time rows. OnThread counts the OS thread
// a call runs on; MeasureThread resolves short calls and Growth compares two input sizes.
// This is an ordinary package because Go cannot share test-only code across packages
// (see internal/stacktest's identical reasoning).
package cputest

import (
	"runtime"
	"sync"
	"time"
)

// OnThread runs op with the calling goroutine locked to its OS thread and returns the CPU time,
// user and system, that thread spent while op ran (thread). It counts op's own goroutine alone.
// Every other goroutine runs on other threads and is left out:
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

// threadResolution is the smallest step the thread clock moves in on this machine, measured
// once (smallestStep). A Linux kernel moves it in steps far under a millisecond; gVisor moves
// it in whole ticks of 10 ms, so a call shorter than 10 ms reads as 0 or 10 ms there.
var threadResolution = sync.OnceValue(func() time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return smallestStep(thread)
})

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

// windowSteps is how many steps of the thread clock's resolution a timed window must last before
// MeasureThread divides it by its runs. A reading is off by up to one step at each end, so this
// keeps that error near 4% of the reading, where a call shorter than a step reads as 0 or one step.
const windowSteps = 50

// MeasureThread returns the CPU time one run of an operation takes on the thread clock
// (OnThread): prepare builds the input of runs runs of an operation, untimed, and returns window,
// which runs them all on the calling goroutine. MeasureThread calls prepare with more runs until
// a window lasts windowSteps steps of the thread clock's resolution, then divides by its runs.
func MeasureThread(prepare func(runs int) (window func())) time.Duration {
	took, _ := measure(threadResolution(), func(runs int) (time.Duration, error) { // OnThread has no error to report
		return OnThread(prepare(runs)), nil
	})
	return took
}

// measure sizes MeasureThread's windows on a clock whose resolution is resolution.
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

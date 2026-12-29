package cputest

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"
)

func OnThread(op func()) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start := thread()
	op()
	return thread() - start
}

var (
	resolution       = sync.OnceValue(func() time.Duration { return smallestStep(Process) })
	threadResolution = sync.OnceValue(func() time.Duration {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		return smallestStep(thread)
	})
)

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

const resolutionSamples = 5

const windowSteps = 50

func Measure(batch func(runs int) (time.Duration, error)) (time.Duration, error) {
	return measure(resolution(), batch)
}

func MeasureThread(prepare func(runs int) (window func())) time.Duration {
	took, _ := measure(threadResolution(), func(runs int) (time.Duration, error) {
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
		runs = max(runs*2, int(int64(runs)*int64(want)*5/(int64(took)*4))+1)
	}
}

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

func Again(run func()) func() func() {
	return func() func() { return run }
}

func TimedWithoutCollections(limit int64, work func()) (time.Duration, error) {
	runtime.GC()
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	limit = min(debug.SetMemoryLimit(-1), limit)
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(limit))
	cycles := gcCycles()
	before := Process()
	work()
	took := Process() - before
	if collected := gcCycles() - cycles; collected != 0 {
		return took, fmt.Errorf("%d collections ran inside a timed window, which grew the memory the runtime holds to the %d MiB limit; their CPU time is in its %s", collected, limit>>20, took.Round(time.Millisecond))
	}
	return took, nil
}

func gcCycles() uint64 {
	sample := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

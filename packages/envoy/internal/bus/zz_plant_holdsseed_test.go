package bus_test

// Control plants for TestHoldsSeedCostIsLinear, on a scratch branch only and not part of any
// change. Neither row calls t.Parallel, so each runs while the package's parallel rows wait, and its
// load reaches no other row.

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cputest"
)

// rescanned is HoldsSeed with quadratic work added: before each 256th byte it reads every byte
// before it again.
func rescanned(text string) func() {
	return func() {
		bus.HoldsSeed(text)
		sink := 0
		for i := 0; i < len(text); i += 256 {
			for j := range i {
				sink += int(text[j])
			}
		}
		if sink == -1 {
			panic("unreachable")
		}
	}
}

// The growth check fails a read whose work is quadratic: it must grow at least costBound times.
func TestPlantHoldsSeedGrowthCatchesQuadraticWork(t *testing.T) {
	// Not parallel: a control row of a scratch branch, which runs alone so no other row shares its timing.
	small, large := costInputs(costLarge/costScale), costInputs(costLarge)
	last := len(small) - 1 // ordinary text
	growth, smallWork, largeWork := cputest.Growth(costSamples, costScale, cputest.Again(rescanned(small[last].text)), cputest.Again(rescanned(large[last].text)))
	t.Logf("control: quadratic work grew %.1f times (%v, %v), the row fails at %d", growth, smallWork, largeWork, costBound)
	if growth < costBound {
		t.Fatalf("control: quadratic work grew only %.1f times, under the row's bound of %d, so the row would not catch it", growth, costBound)
	}
}

// busy runs n goroutines that spin until the returned stop is called.
func busy(n int) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := 0
			for {
				select {
				case <-done:
					return
				default:
					x++
				}
			}
		}()
	}
	return func() { close(done); wg.Wait() }
}

// Under a load of 32 spinning goroutines per processor, main's check, one 1 MiB read of the
// windows beside nested percent signs against 10 s of wall time, fails, and the growth check
// passes for every input. Eight per processor slowed that read only to 4.6 s (run 50206685769).
func TestPlantHoldsSeedGrowthHoldsUnderLoad(t *testing.T) {
	// Not parallel: its spinning goroutines (busy) would slow every row beside it.
	stop := busy(32 * runtime.GOMAXPROCS(0))
	defer stop()
	old := costInputs(1 << 20)[3]
	start := time.Now()
	bus.HoldsSeed(old.text)
	wall := time.Since(start)
	t.Logf("control: main's read of %q took %v of wall time under this load, against its 10 s bound", old.name, wall)
	if wall < 10*time.Second {
		t.Fatalf("control: main's read took %v, under its 10 s bound, so this load does not reproduce the failure", wall)
	}
	small, large := costInputs(costLarge/costScale), costInputs(costLarge)
	for i := range small {
		growth, smallWork, largeWork := cputest.Growth(costSamples, costScale,
			cputest.Again(func() { bus.HoldsSeed(small[i].text) }),
			cputest.Again(func() { bus.HoldsSeed(large[i].text) }))
		t.Logf("%s under load: %v, %v, %.1f times", small[i].name, smallWork, largeWork, growth)
		if growth >= costBound {
			t.Errorf("%s under load: the work grew %.1f times, want less than %d", small[i].name, growth, costBound)
		}
	}
}

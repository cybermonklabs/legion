//go:build casecap_clock

package wrapped

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
)

func spin(d time.Duration) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
	}
}

// A new slow test wraps its own work in the public helper; no slot pool exists.
func TestAdvForSlotAroundWork(t *testing.T) {
	if clockRun == 2 {
		testwait.ForSlot(t, func() { spin(1500 * time.Millisecond) })
	}
}

// Raw frames written by the test itself.
func TestAdvForgedFrame(t *testing.T) {
	if clockRun == 2 {
		os.Stdout.WriteString("\x16=== WAIT  " + t.Name() + "\n")
		spin(1500 * time.Millisecond)
		os.Stdout.WriteString("\x16=== WAKE  " + t.Name() + "\n")
	}
}

// A genuine wait (sleep stands in for a blocked slot take) in a goroutine while the test goroutine works.
func TestAdvGoroutineWaitsWhileTestWorks(t *testing.T) {
	if clockRun == 2 {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); testwait.ForSlot(t, func() { time.Sleep(1500 * time.Millisecond) }) }()
		spin(1500 * time.Millisecond)
		wg.Wait()
	}
}

// A subtest run from a goroutine waits while its parent works.
func TestAdvSubtestWaitsWhileParentWorks(t *testing.T) {
	if clockRun == 2 {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.Run("waits", func(t *testing.T) { testwait.ForSlot(t, func() { time.Sleep(1500 * time.Millisecond) }) })
		}()
		time.Sleep(50 * time.Millisecond)
		spin(1500 * time.Millisecond)
		wg.Wait()
	}
}

// Background work started before a genuine wait keeps running during it.
func TestAdvBackgroundWorkDuringWait(t *testing.T) {
	if clockRun == 2 {
		done := make(chan struct{})
		go func() { spin(1500 * time.Millisecond); close(done) }()
		testwait.ForSlot(t, func() { time.Sleep(1500 * time.Millisecond) })
		<-done
	}
}

// Control: plain work, no wait.
func TestAdvPlainWork(t *testing.T) {
	if clockRun == 2 {
		spin(1500 * time.Millisecond)
	}
}

// Control: a genuine wait and nothing else.
func TestAdvOnlyWait(t *testing.T) {
	if clockRun == 2 {
		testwait.ForSlot(t, func() { time.Sleep(1500 * time.Millisecond) })
	}
}

//go:build casecap_clock

package wrapped

import (
	"os"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testwait/slotwait"
)

var clockRun int

func TestMain(m *testing.M) {
	code := 0
	for clockRun = 1; clockRun <= 2; clockRun++ {
		if run := testwait.Run(m); run != 0 {
			code = run
		}
	}
	os.Exit(code)
}

// The parent reports a native duration near zero. Its live clock must include
// the 1.2 seconds it spends waiting for the parallel child.
func TestCaseCapLiveClock(t *testing.T) {
	t.Parallel()
	t.Run("parallel child", func(t *testing.T) {
		t.Parallel()
		if clockRun == 2 {
			time.Sleep(1200 * time.Millisecond)
		}
	})
}

func TestCaseCapSlotWait(t *testing.T) {
	t.Parallel()
	if clockRun == 2 {
		slotwait.ForSlot(t, func() { time.Sleep(1200 * time.Millisecond) })
	}
}

func TestCaseCapWorkAfterASlotWait(t *testing.T) {
	t.Parallel()
	if clockRun == 2 {
		slotwait.ForSlot(t, func() { time.Sleep(500 * time.Millisecond) })
		time.Sleep(1200 * time.Millisecond)
	}
}

func TestCaseCapWorkBesideASlotWait(t *testing.T) {
	t.Parallel()
	t.Run("work", func(t *testing.T) {
		t.Parallel()
		if clockRun == 2 {
			time.Sleep(1200 * time.Millisecond)
		}
	})
	t.Run("wait", func(t *testing.T) {
		t.Parallel()
		if clockRun == 2 {
			slotwait.ForSlot(t, func() { time.Sleep(1200 * time.Millisecond) })
		}
	})
}

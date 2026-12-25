//go:build casecap_clock

package wrapped

import (
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
)

var clockRun int

func TestMain(m *testing.M) {
	if os.Getenv("LEGION_CASECAP_LIVE_TESTMAIN") == "slow" {
		time.Sleep(65 * time.Second)
	}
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

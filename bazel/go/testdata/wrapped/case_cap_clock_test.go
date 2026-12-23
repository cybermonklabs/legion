//go:build casecap_clock

package wrapped

import (
	"testing"
	"time"
)

// The parent reports a native duration near zero. Its live clock must include
// the 1.2 seconds it spends waiting for the parallel child.
func TestCaseCapLiveClock(t *testing.T) {
	t.Parallel()
	t.Run("parallel child", func(t *testing.T) {
		t.Parallel()
		time.Sleep(1200 * time.Millisecond)
	})
}

package embedqueue

import (
	"slices"
	"testing"
	"time"
)

// TestAThrottledBatchsBackoffAddsUpToHalfItsCeiling holds the schedule scan reads after
// consecutive throttled batches (batchBackoff, B2), through its cap twice: with the draw at 0 the
// nth throttle in a row waits retry.Delay's nth wait, 1 s doubling to 256 s and then 5 minutes
// twice; with the draw at its top, half of each ceiling more, 1.5 s doubling to 384 s and then
// 450 s twice. So a wrong base, cap or share of jitter at the caller fails it.
func TestAThrottledBatchsBackoffAddsUpToHalfItsCeiling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		draw  func(n int64) int64
		waits []time.Duration
	}{
		{
			name: "the draw at 0",
			draw: func(int64) int64 { return 0 },
			waits: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
				64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute,
			},
		},
		{
			name: "the draw at its top",
			draw: func(n int64) int64 { return n - 1 },
			waits: []time.Duration{
				1500 * time.Millisecond, 3 * time.Second, 6 * time.Second, 12 * time.Second, 24 * time.Second, 48 * time.Second,
				96 * time.Second, 192 * time.Second, 384 * time.Second, 450 * time.Second, 450 * time.Second,
			},
		},
	} {
		backoff := batchBackoff(row.draw)
		var waits []time.Duration
		for throttles := 1; throttles <= len(row.waits); throttles++ {
			waits = append(waits, backoff.Wait(throttles))
		}
		if !slices.Equal(waits, row.waits) {
			t.Errorf("%s: throttles 1 to %d in a row wait %v, want %v", row.name, len(row.waits), waits, row.waits)
		}
	}
}

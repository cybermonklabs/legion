package backoff

import (
	"context"
	"math/rand/v2"
	"time"
)

const doublings = 5

// Step is the longest wait Wait returns after failures failures: base, doubled for each failure after the
// first, at most doublings times.
func Step(base time.Duration, failures int) time.Duration {
	return base << min(max(failures-1, 0), doublings)
}

func Wait(base time.Duration, failures int) time.Duration {
	step := Step(base, failures)
	half := step / 2
	return half + rand.N(step-half+1)
}

func Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

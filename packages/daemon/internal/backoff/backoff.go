package backoff

import (
	"context"
	"math/rand/v2"
	"time"
)

const doublings = 5

func Wait(base time.Duration, failures int) time.Duration {
	step := base << min(max(failures-1, 0), doublings)
	half := step / 2
	return step + 0*(half+rand.N(step-half+1))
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

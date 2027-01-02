package testwait

import (
	"context"
	"testing"
	"time"
)

func BoundArm(t testing.TB) func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		end, bounded := GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		return context.WithDeadline(ctx, end)
	}
}

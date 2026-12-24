package testwait

import (
	"context"
	"testing"
	"time"
)

const TeardownGrace = 30 * time.Second

func TeardownDeadline() time.Time {
	end := time.Now().Add(defaultSpan)
	if deadline, bounded := flagDeadline(); bounded && deadline.Add(TeardownGrace).Before(end) {
		return deadline.Add(TeardownGrace)
	}
	return end
}

func TeardownContext(t testing.TB) (context.Context, context.CancelFunc) {
	end := time.Now().Add(defaultSpan)
	if deadline, bounded := teardownDeadlineOf(t); bounded {
		reserve := min(TeardownGrace, max(time.Until(deadline), 0)/4)
		if limit := deadline.Add(-reserve); limit.Before(end) {
			end = limit
		}
	}
	return context.WithDeadline(context.Background(), end)
}

func teardownDeadlineOf(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return named.Deadline()
	}
	return flagDeadline()
}

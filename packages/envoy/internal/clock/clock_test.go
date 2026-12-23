package clock_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

func TestWithShownDeadlinePreservesARealDeadline(t *testing.T) {
	t.Parallel()
	want := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(context.Background(), want)
	defer cancel()
	shown, release := clock.WithShownDeadline(ctx)
	defer release()
	if got, ok := shown.Deadline(); !ok || !got.Equal(want) {
		t.Fatalf("shown deadline = %v (present %t); want %v", got, ok, want)
	}
}

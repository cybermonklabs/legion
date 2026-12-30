package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestPrivateProjectsResyncSharesTheFirstWriteDeadline(t *testing.T) {
	timers := clocktest.New(time.Now())
	ctx := WithPrivateProjectsWriteBudget(t.Context())
	first, cancelFirst := privateProjectsWrites(ctx, timers)
	defer cancelFirst()
	timers.Advance(1500 * time.Millisecond)
	second, cancelSecond := privateProjectsWrites(ctx, timers)
	defer cancelSecond()
	timers.Advance(499 * time.Millisecond)
	if first.Err() != nil || second.Err() != nil {
		t.Fatal("the shared write budget ended before two seconds")
	}
	timers.Advance(time.Millisecond)
	if !errors.Is(first.Err(), context.DeadlineExceeded) || !errors.Is(second.Err(), context.DeadlineExceeded) {
		t.Fatal("a resync received a second two-second budget")
	}
	third, cancelThird := privateProjectsWrites(ctx, timers)
	defer cancelThird()
	if !errors.Is(third.Err(), context.DeadlineExceeded) {
		t.Fatal("a later resync reopened an exhausted write budget")
	}
}

func TestPrivateProjectsConfirmationDoesNotWaitPastItsContextForAPass(t *testing.T) {
	var writer PrivateProjects
	if err := writer.mu.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer writer.mu.unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	confirmed, err := writer.Confirm(ctx, "ONE", "store", StoredPrivateProject{Revision: 5})
	if confirmed || !errors.Is(err, context.Canceled) {
		t.Fatalf("Confirm while a pass holds the lock = %t, %v", confirmed, err)
	}
}

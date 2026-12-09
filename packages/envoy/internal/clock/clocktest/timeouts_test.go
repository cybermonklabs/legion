package clocktest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// IO timeouts keep the test's absolute give-up even when stamp time is far from wall time.
// Other timers still follow the stamp clock, and cancellation still follows the caller.
func TestTimeoutsAtGiveUpKeepsStampClockAndParentEnd(t *testing.T) {
	fake := clocktest.New(time.Date(1980, 1, 2, 3, 4, 5, 0, time.UTC))
	c := clocktest.TimeoutsAtGiveUp(t, fake)
	if got := c.Now(); !got.Equal(fake.Now()) {
		t.Fatalf("stamp time = %v, want %v", got, fake.Now())
	}
	parent, endParent := context.WithCancel(context.Background())
	defer endParent()
	ctx, cancel := c.WithTimeout(parent, time.Nanosecond)
	defer cancel()
	want, bounded := testwait.GiveUpAt(t)
	if got, has := ctx.Deadline(); has != bounded || !got.Equal(want) {
		t.Fatalf("IO deadline = %v (%t), want wall-clock give-up %v (%t)", got, has, want, bounded)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("IO timeout armed %v on the stamp clock, want none", armed)
	}
	timer := c.NewTimer(time.Second)
	defer timer.Stop()
	fake.Advance(time.Second)
	select {
	case got := <-timer.C():
		if !got.Equal(fake.Now()) {
			t.Fatalf("timer fired at %v, want stamp time %v", got, fake.Now())
		}
	default:
		t.Fatal("the stamp clock's advance did not fire its timer")
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("moving stamp time ended the IO timeout: %v", err)
	}
	endParent()
	if err := ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("IO context after parent cancellation = %v, want context.Canceled", err)
	}
}

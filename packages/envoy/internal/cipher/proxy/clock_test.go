package proxy

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

// systemStepClock is systemClock's wait, sleepUntil with systemSleepStep, on a clocktest.Held fake
// in place of time.Now, which a bubble runs on but cannot move back. Its wait reads the fake from a
// goroutine of its own, as the fake's lock allows.
type systemStepClock struct{ *clocktest.Fake }

func (c systemStepClock) SleepUntil(ctx context.Context, t time.Time) bool {
	return sleepUntil(ctx, t, c.Now, systemSleepStep)
}

func systemStepWait(*testing.T) (Clock, func(at time.Time)) {
	clock := clocktest.Held()
	return systemStepClock{clock}, clock.Set
}

// TestSleepUntilReturnsAtItsMomentAndNoSooner: the wait the renewal loop takes until the moment
// its "proxy intermediate renewal" line records does not return while the clock reads before that
// moment, and returns true within one step once the clock reaches it. The wait runs in a
// synctest bubble with systemClock's step (systemSleepStep), as systemClock.SleepUntil calls it,
// on a clocktest.Held fake in place of time.Now. The test moves its reading with the fake's Set.
//
// The moment is an hour ahead, and synctest.Wait shows the wait has not returned at once.
// The clock is held a minute before the moment for three steps by moving it back every second;
// after each step synctest.Wait shows that the wait has not returned. Then the clock is moved to
// the moment, and one step later the wait has returned true. A wait whose context ends returns
// false at once, and a wait whose context has ended returns false even at its moment.
//
// cmd/cipherd's TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft proves the moment the broker
// waits for but does not hold the broker's clock a minute short of it, so a wait that returns early
// passes there. Its broker waits on OffsetFileClock.SleepUntil, which is sleepUntil with
// offsetSleepStep on a Now that reads the offset file: this test fails a sleepUntil that returns
// early, and runs neither OffsetFileClock's SleepUntil nor its Now.
//
// Returning once an hour or less is left makes the wait return at once; returning once a minute
// or less is left makes it return while the clock is held a minute before its moment.
func TestSleepUntilReturnsAtItsMomentAndNoSooner(t *testing.T) {
	const heldSteps = 3
	// rewrite is how often the clock is moved back while it is held. It is less than a minute,
	// so the clock, which runs on with the bubble's between two moves, does not reach the moment.
	const rewrite = time.Second
	for _, row := range []struct {
		name string
		step time.Duration
		// moved is what moves the clock's reading, as a failure names it.
		moved string
		clock func(*testing.T) (Clock, func(at time.Time))
	}{
		{"sleepUntil with systemClock's step", systemSleepStep, "the offset", systemStepWait},
	} {
		t.Run(row.name+", the clock held a minute short and then moved to the moment", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock, readAt := row.clock(t)
				ctx := t.Context()
				target := time.Now().Add(time.Hour)
				short := target.Add(-time.Minute)
				returned := make(chan bool, 1)
				go func() { returned <- clock.SleepUntil(ctx, target) }()
				stillWaiting := func(when string) {
					t.Helper()
					synctest.Wait()
					select {
					case got := <-returned:
						t.Fatalf("%s, the wait for %s with a step of %v returned %v: the wait returned before its moment",
							when, target.UTC().Format(time.RFC3339), row.step, got)
					default:
					}
				}
				stillWaiting("with the clock an hour before the moment and not yet moved")
				readAt(short)
				for held := 1; held <= heldSteps; held++ {
					for end := time.Now().Add(row.step); time.Now().Before(end); {
						time.Sleep(rewrite)
						readAt(short)
					}
					stillWaiting(fmt.Sprintf("with the clock held at %s, a minute before the moment, for %d step(s)", short.UTC().Format(time.RFC3339), held))
				}
				readAt(target)
				time.Sleep(row.step)
				synctest.Wait()
				select {
				case got := <-returned:
					if !got {
						t.Fatalf("the wait with a step of %v returned false after the clock reached its moment %s; want true, since its context has not ended",
							row.step, target.UTC().Format(time.RFC3339))
					}
				default:
					t.Fatalf("one step (%v) after %s moved the clock to the moment %s, the wait has not returned; want it to return within one step",
						row.step, row.moved, target.UTC().Format(time.RFC3339))
				}
			})
		})
		t.Run(row.name+", its context ended", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock, _ := row.clock(t)
				ctx, cancel := context.WithCancel(t.Context())
				target := time.Now().Add(time.Hour)
				returned := make(chan bool, 1)
				go func() { returned <- clock.SleepUntil(ctx, target) }()
				synctest.Wait()
				cancel()
				synctest.Wait()
				select {
				case got := <-returned:
					if got {
						t.Fatalf("the wait with a step of %v, for a moment an hour ahead, returned true, and its context ended before that moment; want false", row.step)
					}
				default:
					t.Fatalf("the wait with a step of %v has not returned when its context ended; want it to return false at once", row.step)
				}
				if clock.SleepUntil(ctx, clock.Now()) {
					t.Fatalf("a wait with a step of %v whose context had ended returned true at its moment; want false", row.step)
				}
			})
		})
	}
}

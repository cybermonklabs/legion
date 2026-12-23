package clock_test

import (
	"context"
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	"errors"
||||||| 31582146
	"errors"
	"runtime"
=======
>>>>>>> f18118e6
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
// If this test fails because it is brittle, delete it.
func TestWithShownDeadlineShowsADeadlineOnlyWhereTheContextReportsNone(t *testing.T) {
	reported, cancelReported := context.WithTimeout(context.Background(), time.Hour)
	defer cancelReported()
	if shown, release := clock.WithShownDeadline(reported); shown != reported {
		release()
		t.Fatal("a context that reports its deadline was shown another; want it handed on as it is")
	}

	fake := clocktest.New(time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC))
	hidden, cancelHidden := fake.WithTimeout(context.Background(), time.Minute)
	defer cancelHidden()
	if _, has := hidden.Deadline(); has {
		t.Fatal("control: the fake's deadline context reports a deadline, so nothing here is shown one")
	}
	shown, release := clock.WithShownDeadline(hidden)
||||||| 31582146
// WithShownDeadline hands on a context that reports its deadline as it is. A context that reports
// none, as a fake's deadline context does, is shown a deadline, and still ends where its own end
// comes, here the fake reaching its deadline.
func TestWithShownDeadlineShowsADeadlineOnlyWhereTheContextReportsNone(t *testing.T) {
	reported, cancelReported := context.WithTimeout(context.Background(), time.Hour)
	defer cancelReported()
	if shown, release := clock.WithShownDeadline(reported); shown != reported {
		release()
		t.Fatal("a context that reports its deadline was shown another; want it handed on as it is")
	}

	fake := clocktest.New(time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC))
	hidden, cancelHidden := fake.WithTimeout(context.Background(), time.Minute)
	defer cancelHidden()
	if _, has := hidden.Deadline(); has {
		t.Fatal("control: the fake's deadline context reports a deadline, so nothing here is shown one")
	}
	shown, release := clock.WithShownDeadline(hidden)
=======
func TestWithShownDeadlinePreservesARealDeadline(t *testing.T) {
	t.Parallel()
	want := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(context.Background(), want)
	defer cancel()
	shown, release := clock.WithShownDeadline(ctx)
>>>>>>> f18118e6
	defer release()
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	if _, has := shown.Deadline(); !has {
		t.Fatal("a context that reports no deadline was shown none; want one shown")
	}
	if err := shown.Err(); err != nil {
		t.Fatalf("the shown context ended before the fake reached its deadline: %v", err)
	}
	fake.Advance(time.Minute)
	testwait.Receive(t, "the shown context to end once the fake reached its deadline", shown.Done())
	if err := shown.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the shown context ended with %v, want the fake's context.DeadlineExceeded", err)
	}
}
||||||| 31582146
	if _, has := shown.Deadline(); !has {
		t.Fatal("a context that reports no deadline was shown none; want one shown")
	}
	if err := shown.Err(); err != nil {
		t.Fatalf("the shown context ended before the fake reached its deadline: %v", err)
	}
	fake.Advance(time.Minute)
	testwait.Receive(t, "the shown context to end once the fake reached its deadline", shown.Done())
	if err := shown.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the shown context ended with %v, want the fake's context.DeadlineExceeded", err)
	}
}

// A shown context ends at the moment the test moves the fake past its deadline, as the fake's own
// deadline context does, so a test that reads it right after the move sees it ended: both the
// view WithShownDeadline gives a fake's context and WithShownTimeout's context on a fake. The move
// and the read run with one P (runtime.GOMAXPROCS(1)) and nothing between them blocks, so no other
// goroutine runs between the two: a shown context that ends later, on a goroutine of the context
// package that watches the fake's Done, is still live at the read on every run. The test is not
// parallel, so no other test of the package runs while it holds one P.
func TestAShownContextEndsAtTheMoveOfTheFake(t *testing.T) {
	for _, form := range []struct {
		name string
		show func(fake *clocktest.Fake) (context.Context, context.CancelFunc)
	}{
		{"WithShownDeadline of a fake's context", func(fake *clocktest.Fake) (context.Context, context.CancelFunc) {
			hidden, cancelHidden := fake.WithTimeout(context.Background(), time.Minute)
			shown, release := clock.WithShownDeadline(hidden)
			return shown, func() { release(); cancelHidden() }
		}},
		{"WithShownTimeout on a fake", func(fake *clocktest.Fake) (context.Context, context.CancelFunc) {
			return clock.WithShownTimeout(fake, context.Background(), time.Minute)
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			epoch := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
			fake := clocktest.New(epoch)
			shown, cancel := form.show(fake)
			defer cancel()
			if _, has := shown.Deadline(); !has {
				t.Fatal("the context was shown no deadline; want one shown")
			}
			if err := shown.Err(); err != nil {
				t.Fatalf("control: the shown context ended before the fake moved: %v", err)
			}
			procs := runtime.GOMAXPROCS(1)
			fake.Set(epoch.Add(time.Minute))
			err := shown.Err()
			var done bool
			select {
			case <-shown.Done():
				done = true
			default:
			}
			runtime.GOMAXPROCS(procs)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("right after the fake reached the deadline the shown context's error is %v, want context.DeadlineExceeded", err)
			}
			if !done {
				t.Fatal("right after the fake reached the deadline the shown context's Done is open")
			}
		})
	}
}

// WithShownTimeout's one cancel releases the clock's own deadline: on a fake, the context is shown
// a deadline and the fake holds the timeout's, and once the cancel has run the context has ended
// and the fake holds nothing armed.
func TestWithShownTimeoutsCancelReleasesTheClocksDeadline(t *testing.T) {
	epoch := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(epoch)
	shown, cancel := clock.WithShownTimeout(fake, context.Background(), time.Minute)
	if _, has := shown.Deadline(); !has {
		cancel()
		t.Fatal("the fake's timeout was shown no deadline; want one shown")
	}
	if armed, want := fake.Armed(), epoch.Add(time.Minute); len(armed) != 1 || !armed[0].Equal(want) {
		cancel()
		t.Fatalf("the fake holds %v armed, want only the timeout's deadline %v", armed, want)
	}
	cancel()
	if err := shown.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("the shown context ended with %v once its cancel ran, want context.Canceled", err)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the fake still holds %v armed once the cancel ran, want nothing: the cancel left the clock's own deadline", armed)
	}
}
=======
	if got, ok := shown.Deadline(); !ok || !got.Equal(want) {
		t.Fatalf("shown deadline = %v (present %t); want %v", got, ok, want)
	}
}
>>>>>>> f18118e6

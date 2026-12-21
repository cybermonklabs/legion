package clocktest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var epoch = time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)

// childEnv tells the re-executed test binary to run the child its parent names
// (TestAMoveWhoseFunctionNeverReturnsChild, TestAStartedMoveThatGivesUpChild), each of which skips
// in an ordinary run.
const childEnv = "CLOCKTEST_CHILD"

// childTimeout is the -timeout TestAStartedMoveThatGivesUpFailsTheTestByName gives its child: the
// child's join gives up 5 s into the run, 30 s (the shared wait's margin) before its deadline. The
// join's failure names its last reading of the move, so the 5 s is room, on a loaded machine, for
// the child to start and for its move to fire the timer and wait for the function before the join
// gives up; a join that gave up as it began could read the move before it waits and fail with
// another line.
const childTimeout = "35s"

// moveChildTimeout is the -timeout TestAMoveGivesUpNamingAFunctionThatNeverReturns gives its child:
// the margin itself, so the child's move gives up as it begins, 30 s before the deadline where Go's
// alarm would end it. The move's give-up names no reading, so the child needs no room before it.
const moveChildTimeout = "30s"

// A move waits for each AfterFunc's function through the wait the tests share: under a short
// -timeout a function that never returns ends the move 30 s before the deadline and before Go's
// alarm, with a panic whose text, written to stderr at once as well, names the timer's deadline
// and the move's target (TestAMoveWhoseFunctionNeverReturnsChild).
func TestAMoveGivesUpNamingAFunctionThatNeverReturns(t *testing.T) {
	// The child is waited for through Returns, and runs on testwait.Context, which ends it where
	// that wait gives up, so this row cannot outlast its own binary's deadline.
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestAMoveWhoseFunctionNeverReturnsChild$", "-test.timeout="+moveChildTimeout, "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	var ran error
	testwait.Returns(t, "the child under -timeout "+moveChildTimeout+" to exit", func() { ran = child.Run() })
	if ran == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s\nstderr:\n%s", &stdout, &stderr)
	}
	if strings.Contains(stdout.String(), "panic: test timed out") || strings.Contains(stderr.String(), "panic: test timed out") {
		t.Fatalf("the child's move ran into the binary's deadline rather than giving up before it:\n%s\nstderr:\n%s", &stdout, &stderr)
	}
	line := "testwait: clocktest: gave up waiting for the function of the AfterFunc due at 2026-09-22T12:00:01Z, which a move to 2026-09-22T12:00:05Z fired, to return 30s before the test binary's deadline"
	if !slices.Contains(strings.Split(stderr.String(), "\n"), line) {
		t.Errorf("the child wrote no stderr line %q; its stderr:\n%s", line, &stderr)
	}
	if !strings.Contains(stderr.String(), "panic: "+line) {
		t.Errorf("the child's move did not panic with %q; its output:\n%s\nstderr:\n%s", line, &stdout, &stderr)
	}
}

// A started move whose timer's function never returns fails the test that joins it, by name, on
// the test goroutine, and the test binary goes on: join's wait is the move's one bound, and its
// give-up names the move and the function the move waits for, by its timer's deadline and the
// move's target (TestAStartedMoveThatGivesUpChild, under -timeout 35s, whose join gives up 5 s in).
// The negative controls: a started move that waits for its function through the shared wait, as a
// move on the test goroutine does, panics at that wait's give-up and ends the child; a join whose
// reading does not name the function the move waits for fails the line the row reads.
func TestAStartedMoveThatGivesUpFailsTheTestByName(t *testing.T) {
	// As in TestAMoveGivesUpNamingAFunctionThatNeverReturns, the child is waited for through
	// Returns and runs on testwait.Context, so this row cannot outlast its own binary's deadline.
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestAStartedMoveThatGivesUpChild$", "-test.timeout="+childTimeout, "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	var ran error
	testwait.Returns(t, "the child under -timeout "+childTimeout+" to exit", func() { ran = child.Run() })
	if ran == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s\nstderr:\n%s", &stdout, &stderr)
	}
	if strings.Contains(stdout.String(), "panic:") || strings.Contains(stderr.String(), "panic:") {
		t.Fatalf("the child panicked rather than failing its test by name:\n%s\nstderr:\n%s", &stdout, &stderr)
	}
	for _, want := range []string{
		"testwait: TestAStartedMoveThatGivesUpChild: gave up waiting for the move past the timer due at 1s to return 30s before the test binary's deadline; last read: the move waits for the function of the AfterFunc due at 2026-09-22T12:00:01Z, which a move to 2026-09-22T12:00:05Z fired, to return",
		"--- FAIL: TestAStartedMoveThatGivesUpChild (",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the child's output does not say %q:\n%s\nstderr:\n%s", want, &stdout, &stderr)
		}
	}
}

// AdvanceWhen does not set a held fake back to its target after a timer's function takes wall
// time. A target that is already past still fires an overdue timer without moving the fake back.
func TestAdvanceWhenNeverMovesAHeldClockBack(t *testing.T) {
	for _, row := range []struct {
		name    string
		delay   time.Duration
		overdue bool
	}{
		{name: "a deadline ahead", delay: time.Hour},
		{name: "a deadline passed", delay: 20 * time.Millisecond, overdue: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			// A bubble (testing/synctest) runs the held fake on the bubble's clock, so the timer's
			// function takes its wall time without the test spending it.
			testwait.Bubble(t, func(t testing.TB) {
				c := clocktest.Held()
				seen := make(chan time.Time, 1)
				c.AfterFunc(row.delay, func() {
					testwait.Pause(50 * time.Millisecond)
					seen <- c.Now()
				})
				deadline := c.Armed()[0]
				if row.overdue {
					testwait.Until(t, "the held clock to pass the armed deadline by another timer delay", func() (time.Time, bool) {
						now := c.Now()
						return now, now.After(deadline.Add(row.delay))
					})
				}
				before := c.Now()
				if _, moved := c.AdvanceWhen(func(time.Time, []time.Time) (time.Time, bool) { return deadline, true }); !moved {
					t.Fatal("AdvanceWhen did not move on an answer of yes")
				}
				select {
				case inside := <-seen:
					after := c.Now()
					if after.Before(inside) {
						t.Errorf("after AdvanceWhen the held clock reads %s, %v behind the %s its timer's function saw", after, inside.Sub(after), inside)
					}
					if after.Before(before) {
						t.Errorf("AdvanceWhen moved the held clock back from %s to %s (%v)", before, after, before.Sub(after))
					}
				default:
					t.Fatal("the timer's function did not report its reading before AdvanceWhen returned")
				}
			})
		})
	}
}

// contextEnding is how a context ended: its Err and its Cause, printed by name.
type contextEnding struct{ err, cause error }

func (e contextEnding) String() string { return fmt.Sprintf("Err %v, Cause %v", e.err, e.cause) }

// WithTimeoutCause ends as context.WithTimeoutCause does, on the fake as on the real clock: at its
// deadline with context.DeadlineExceeded as its error and the cause it was given, or
// context.DeadlineExceeded as its cause too when that cause is nil; with context.Canceled as both
// once its cancel runs first; and before it is returned when its wait is zero or less. The real
// clock's deadlines here are a millisecond, each waited for on its own Done.
func TestWithTimeoutCauseEndsAsTheContextPackagesDoes(t *testing.T) {
	cause := errors.New("the allowance ended")
	type ending = contextEnding
	ended := func(ctx context.Context) ending { return ending{ctx.Err(), context.Cause(ctx)} }
	fake := clocktest.New(epoch)

	realAtDeadline, cancel := clock.Real().WithTimeoutCause(context.Background(), time.Millisecond, cause)
	defer cancel()
	testwait.Receive(t, "the real clock's context at its deadline", realAtDeadline.Done())
	fakeAtDeadline, cancel := fake.WithTimeoutCause(context.Background(), time.Minute, cause)
	defer cancel()
	fake.Advance(time.Minute)
	testwait.Receive(t, "the fake's context at its deadline", fakeAtDeadline.Done())
	want := ending{context.DeadlineExceeded, cause}
	if got := ended(realAtDeadline); got != want {
		t.Errorf("the real clock's context at its deadline ended %+v, want %+v", got, want)
	}
	if got := ended(fakeAtDeadline); got != want {
		t.Errorf("the fake's context at its deadline ended %+v, want %+v, as the real clock's does", got, want)
	}

	realCancelled, cancelReal := clock.Real().WithTimeoutCause(context.Background(), time.Hour, cause)
	fakeCancelled, cancelFake := fake.WithTimeoutCause(context.Background(), time.Hour, cause)
	cancelReal()
	cancelFake()
	want = ending{context.Canceled, context.Canceled}
	if got := ended(realCancelled); got != want {
		t.Errorf("the real clock's context cancelled first ended %+v, want %+v", got, want)
	}
	if got := ended(fakeCancelled); got != want {
		t.Errorf("the fake's context cancelled first ended %+v, want %+v, as the real clock's does", got, want)
	}

	realSpent, cancel := clock.Real().WithTimeoutCause(context.Background(), 0, cause)
	defer cancel()
	fakeSpent, cancel := fake.WithTimeoutCause(context.Background(), 0, cause)
	defer cancel()
	want = ending{context.DeadlineExceeded, cause}
	if got := ended(realSpent); got != want {
		t.Errorf("the real clock's context of no wait read %+v as it was returned, want %+v", got, want)
	}
	if got := ended(fakeSpent); got != want {
		t.Errorf("the fake's context of no wait read %+v as it was returned, want %+v, as the real clock's does", got, want)
	}

	realNoCause, cancel := clock.Real().WithTimeoutCause(context.Background(), time.Millisecond, nil)
	defer cancel()
	testwait.Receive(t, "the real clock's context of no cause at its deadline", realNoCause.Done())
	fakeNoCause, cancel := fake.WithTimeoutCause(context.Background(), time.Minute, nil)
	defer cancel()
	fake.Advance(time.Minute)
	testwait.Receive(t, "the fake's context of no cause at its deadline", fakeNoCause.Done())
	want = ending{context.DeadlineExceeded, context.DeadlineExceeded}
	if got := ended(realNoCause); got != want {
		t.Errorf("the real clock's context of no cause at its deadline ended %+v, want %+v", got, want)
	}
	if got := ended(fakeNoCause); got != want {
		t.Errorf("the fake's context of no cause at its deadline ended %+v, want %+v, as the real clock's does", got, want)
	}
}

// TestAMoveWhoseFunctionNeverReturnsChild is the child of
// TestAMoveGivesUpNamingAFunctionThatNeverReturns, run under -timeout 30s: its move fires a
// function that never returns, and gives up as it begins, 30 s before its deadline. It runs only
// when the parent re-executes this binary.
func TestAMoveWhoseFunctionNeverReturnsChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestAMoveGivesUpNamingAFunctionThatNeverReturns")
	}
	c := clocktest.New(epoch)
	never := make(chan struct{})
	c.AfterFunc(time.Second, func() { <-never })
	c.Advance(5 * time.Second)
	t.Fatal("the move returned, though the function it fired never does")
}

// TestAStartedMoveThatGivesUpChild is the child of TestAStartedMoveThatGivesUpFailsTheTestByName,
// run under -timeout 35s: it starts a move (StartMove) that fires a function that never returns,
// and joins it; the join gives up 5 s in. Its verdict is the join's alone. It runs only when the
// parent re-executes this binary.
func TestAStartedMoveThatGivesUpChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestAStartedMoveThatGivesUpFailsTheTestByName")
	}
	c := clocktest.New(epoch)
	never := make(chan struct{})
	c.AfterFunc(time.Second, func() { <-never })
	join := c.StartMove("the move past the timer due at 1s", epoch.Add(5*time.Second))
	join(t)
}

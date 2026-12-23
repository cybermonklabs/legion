package clocktest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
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

// WithDeadlineCause ends as context.WithDeadlineCause does, on the fake as on the real clock: at
// its deadline with context.DeadlineExceeded as its error and the cause it was given, or
// context.DeadlineExceeded as its cause too when that cause is nil; with context.Canceled as both
// once its cancel runs first; and with its parent's error and cause where the parent's earlier
// deadline ends it, though one move of the fake goes past both deadlines, which is how
// mergewindow's ask tells the pass's deadline from a parent's. The real clock's deadlines here
// are a millisecond or two, each waited for on its own Done.
func TestWithDeadlineCauseEndsAsTheContextPackagesDoes(t *testing.T) {
	cause := errors.New("the pass's deadline")
	type ending = contextEnding
	ended := func(ctx context.Context) ending { return ending{ctx.Err(), context.Cause(ctx)} }
	fake := clocktest.New(epoch)

	realAtDeadline, cancel := clock.Real().WithDeadlineCause(context.Background(), time.Now().Add(time.Millisecond), cause)
	defer cancel()
	testwait.Receive(t, "the real clock's context at its deadline", realAtDeadline.Done())
	fakeAtDeadline, cancel := fake.WithDeadlineCause(context.Background(), fake.Now().Add(time.Minute), cause)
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

	realCancelled, cancelReal := clock.Real().WithDeadlineCause(context.Background(), time.Now().Add(time.Hour), cause)
	fakeCancelled, cancelFake := fake.WithDeadlineCause(context.Background(), fake.Now().Add(time.Hour), cause)
	cancelReal()
	cancelFake()
	want = ending{context.Canceled, context.Canceled}
	if got := ended(realCancelled); got != want {
		t.Errorf("the real clock's context cancelled first ended %+v, want %+v", got, want)
	}
	if got := ended(fakeCancelled); got != want {
		t.Errorf("the fake's context cancelled first ended %+v, want %+v, as the real clock's does", got, want)
	}

	realNoCause, cancel := clock.Real().WithDeadlineCause(context.Background(), time.Now().Add(time.Millisecond), nil)
	defer cancel()
	testwait.Receive(t, "the real clock's context of no cause at its deadline", realNoCause.Done())
	fakeNoCause, cancel := fake.WithDeadlineCause(context.Background(), fake.Now().Add(time.Minute), nil)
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

	start := time.Now()
	realParent, cancel := context.WithDeadline(context.Background(), start.Add(time.Millisecond))
	defer cancel()
	realChild, cancel := clock.Real().WithDeadlineCause(realParent, start.Add(2*time.Millisecond), cause)
	defer cancel()
	realPast, cancel := context.WithDeadline(context.Background(), start.Add(2*time.Millisecond))
	defer cancel()
	testwait.Receive(t, "the real clock's context under a parent's earlier deadline", realChild.Done())
	testwait.Receive(t, "the real clock's own deadline of that context", realPast.Done())
	fakeParent, cancel := fake.WithDeadline(context.Background(), fake.Now().Add(time.Minute))
	defer cancel()
	fakeChild, cancel := fake.WithDeadlineCause(fakeParent, fake.Now().Add(2*time.Minute), cause)
	defer cancel()
	fake.Advance(3 * time.Minute)
	testwait.Receive(t, "the fake's context under a parent's earlier deadline", fakeChild.Done())
	want = ending{context.DeadlineExceeded, context.DeadlineExceeded}
	if got := ended(realChild); got != want {
		t.Errorf("the real clock's context under a parent's earlier deadline ended %+v past its own, want the parent's %+v", got, want)
	}
	if got := ended(fakeChild); got != want {
		t.Errorf("the fake's context under a parent's earlier deadline ended %+v past its own, want the parent's %+v, as the real clock's does", got, want)
	}
}

// One move of the fake past a parent's earlier deadline and its child's later one gives the child
// the parent's end, its error and its cause, as context.WithDeadlineCause's child under an earlier
// parent has, on each fake (New, Held, and WithNow over a New): the deep review's seed of #12464
// (its run daemon-go-20261223T101107Z-5864f0d6a035-6c68f3ad66dd148f, where the child took its own
// later cause at the first try on each of the three). It runs on one processor, where the context
// package's watch of the parent, a goroutine, cannot run inside the move. Each case also holds:
//   - deadlines at the same moment: the parent's end wins.
//   - a context of the context package's between them: the child still takes the parent's.
//   - a grandparent's deadline before a parent's and a child's later than it: the grandparent's.
//   - a parent cancelled before the move: the child ends cancelled, not at its deadline.
//   - control: a child whose own deadline is the earlier one ends with its own cause.
func TestAParentsEarlierDeadlineEndsItsChildAcrossOneMove(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	parentCause, childCause := errors.New("the parent's earlier deadline"), errors.New("the child's later deadline")
	type ending = contextEnding
	// betweenKey names a value of a context of the context package's between parent and child.
	type betweenKey struct{}
	ended := func(ctx context.Context) ending { return ending{ctx.Err(), context.Cause(ctx)} }
	for _, fakes := range []struct {
		name string
		make func() (*clocktest.Fake, clock.Clock)
	}{
		{"New", func() (*clocktest.Fake, clock.Clock) { f := clocktest.New(epoch); return f, f }},
		{"Held", func() (*clocktest.Fake, clock.Clock) { f := clocktest.Held(); return f, f }},
		{"WithNow", func() (*clocktest.Fake, clock.Clock) {
			f := clocktest.New(epoch)
			return f, clocktest.WithNow(f, f.Now)
		}},
	} {
		t.Run(fakes.name, func(t *testing.T) {
			f, c := fakes.make()
			for _, row := range []struct {
				name string
				// child makes the child under the parent, whose deadline is at parentAt.
				child    func(parent context.Context, start time.Time) (context.Context, context.CancelFunc)
				parentAt time.Duration
				// cancelParent cancels the parent before the move.
				cancelParent bool
				want         ending
			}{
				{name: "the deep review's seed: the parent at 1m, the child at 2m", parentAt: time.Minute,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						return c.WithDeadlineCause(p, s.Add(2*time.Minute), childCause)
					}, want: ending{context.DeadlineExceeded, parentCause}},
				{name: "both at 1m", parentAt: time.Minute,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						return c.WithDeadlineCause(p, s.Add(time.Minute), childCause)
					}, want: ending{context.DeadlineExceeded, parentCause}},
				{name: "a context of the context package's between them", parentAt: time.Minute,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						between, cancelBetween := context.WithCancel(context.WithValue(p, betweenKey{}, "between"))
						child, cancelChild := c.WithDeadlineCause(between, s.Add(2*time.Minute), childCause)
						return child, func() { cancelChild(); cancelBetween() }
					}, want: ending{context.DeadlineExceeded, parentCause}},
				{name: "the grandparent at 1m, the parent at 3m, the child at 2m", parentAt: time.Minute,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						parent, cancelParent := c.WithDeadlineCause(p, s.Add(3*time.Minute), errors.New("the middle deadline"))
						child, cancelChild := c.WithDeadlineCause(parent, s.Add(2*time.Minute), childCause)
						return child, func() { cancelChild(); cancelParent() }
					}, want: ending{context.DeadlineExceeded, parentCause}},
				{name: "the parent cancelled before the move", parentAt: time.Hour, cancelParent: true,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						return c.WithDeadlineCause(p, s.Add(2*time.Minute), childCause)
					}, want: ending{context.Canceled, context.Canceled}},
				{name: "control: the child at 1m, the parent at 2m", parentAt: 2 * time.Minute,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						return c.WithDeadlineCause(p, s.Add(time.Minute), childCause)
					}, want: ending{context.DeadlineExceeded, childCause}},
			} {
				t.Run(row.name, func(t *testing.T) {
					for try := range 30 {
						start := c.Now()
						parent, cancelParent := c.WithDeadlineCause(t.Context(), start.Add(row.parentAt), parentCause)
						child, cancelChild := row.child(parent, start)
						if row.cancelParent {
							cancelParent()
						}
						f.Advance(3 * time.Minute)
						testwait.Receive(t, "the child's end", child.Done())
						got := ended(child)
						cancelChild()
						cancelParent()
						if got != row.want {
							t.Fatalf("try %d: one move past both deadlines ended the child %v, want %v", try, got, row.want)
						}
					}
				})
			}
		})
	}
}

// A child that context.WithoutCancel detached from a fake parent, directly or under a WithValue,
// keeps its own deadline and cause, as context.WithDeadlineCause's child of such a parent does, on
// each fake: the quality and final reviews' case of #12464 at 88dc2c67, where the child took the
// parent's end, as the window's request keys detach their bounds (api/request_keys.go). After the
// parent's 1m deadline, or its cancel, the child is live with its own 2m deadline armed, and a move
// past 2m ends it with its own cause. A context.WithCancel of a WithoutCancel still differs from
// context.WithDeadline (the package doc), so it has no row here.
func TestAChildWithoutCancelDetachedKeepsItsOwnDeadline(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	parentCause, childCause := errors.New("the parent's earlier deadline"), errors.New("the child's own deadline")
	type betweenKey struct{}
	for _, fakes := range []struct {
		name string
		make func() (*clocktest.Fake, clock.Clock)
	}{
		{"New", func() (*clocktest.Fake, clock.Clock) { f := clocktest.New(epoch); return f, f }},
		{"Held", func() (*clocktest.Fake, clock.Clock) { f := clocktest.Held(); return f, f }},
		{"WithNow", func() (*clocktest.Fake, clock.Clock) {
			f := clocktest.New(epoch)
			return f, clocktest.WithNow(f, f.Now)
		}},
	} {
		t.Run(fakes.name, func(t *testing.T) {
			f, c := fakes.make()
			for _, shape := range []struct {
				name   string
				detach func(context.Context) context.Context
			}{
				{"WithoutCancel", context.WithoutCancel},
				{"a WithValue of a WithoutCancel", func(p context.Context) context.Context {
					return context.WithValue(context.WithoutCancel(p), betweenKey{}, "between")
				}},
			} {
				for _, end := range []string{"at its deadline", "by its cancel"} {
					t.Run(shape.name+", the parent ending "+end, func(t *testing.T) {
						start := c.Now()
						parent, cancelParent := c.WithDeadlineCause(t.Context(), start.Add(time.Minute), parentCause)
						defer cancelParent()
						child, cancelChild := c.WithDeadlineCause(shape.detach(parent), start.Add(2*time.Minute), childCause)
						defer cancelChild()
						if end == "by its cancel" {
							cancelParent()
						}
						f.Advance(90 * time.Second)
						if parent.Err() == nil {
							t.Fatalf("control: the parent is live at 1m30s, past its deadline")
						}
						if err := child.Err(); err != nil {
							t.Fatalf("the child ended at 1m30s, before its own deadline: %v, %v", err, context.Cause(child))
						}
						if armed := f.Armed(); !slices.Contains(armed, start.Add(2*time.Minute)) {
							t.Fatalf("at 1m30s the fake holds %v armed, want the child's own deadline %s", armed, start.Add(2*time.Minute))
						}
						f.Advance(time.Minute)
						testwait.Receive(t, "the child's end at its own deadline", child.Done())
						if got, want := (contextEnding{child.Err(), context.Cause(child)}), (contextEnding{context.DeadlineExceeded, childCause}); got != want {
							t.Fatalf("the child ended %v at its own deadline, want %v", got, want)
						}
					})
				}
			}
		})
	}
}

// A child made under a context.WithCancel of a WithoutCancel of a fake parent whose deadline is
// earlier arms its own timer, so a goroutine that read the child's Done before the parent ended is
// woken in the move that passes the child's own deadline: the deep and final reviews' case of #12464
// at f5a15e83, where the child armed no timer, its inner sat under the WithCancel the parent never
// reaches, and that Done stayed open for good. On each fake, with the parent ending at its 1m
// deadline or by its cancel before the move, the Done read before one move to 3m is closed when the
// move returns, and the child ends with the parent's end, the difference from context.WithDeadline
// the package doc names. The bound is the fake's move, not the wall clock.
func TestAChildUnderAWithCancelOfAWithoutCancelEndsByItsOwnTimer(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	parentCause, childCause := errors.New("the parent's earlier deadline"), errors.New("the child's own deadline")
	for _, fakes := range []struct {
		name string
		make func() (*clocktest.Fake, clock.Clock)
	}{
		{"New", func() (*clocktest.Fake, clock.Clock) { f := clocktest.New(epoch); return f, f }},
		{"Held", func() (*clocktest.Fake, clock.Clock) { f := clocktest.Held(); return f, f }},
		{"WithNow", func() (*clocktest.Fake, clock.Clock) {
			f := clocktest.New(epoch)
			return f, clocktest.WithNow(f, f.Now)
		}},
	} {
		t.Run(fakes.name, func(t *testing.T) {
			f, c := fakes.make()
			for _, row := range []struct {
				name   string
				cancel bool
				want   contextEnding
			}{
				{"the parent ending at its deadline", false, contextEnding{context.DeadlineExceeded, parentCause}},
				{"the parent ending by its cancel", true, contextEnding{context.Canceled, context.Canceled}},
			} {
				t.Run(row.name, func(t *testing.T) {
					start := c.Now()
					parent, cancelParent := c.WithDeadlineCause(t.Context(), start.Add(time.Minute), parentCause)
					defer cancelParent()
					between, cancelBetween := context.WithCancel(context.WithoutCancel(parent))
					defer cancelBetween()
					child, cancelChild := c.WithDeadlineCause(between, start.Add(2*time.Minute), childCause)
					defer cancelChild()
					done := child.Done()
					if row.cancel {
						cancelParent()
					}
					f.Advance(3 * time.Minute)
					select {
					case <-done:
					default:
						t.Fatalf("the child's Done, read before the parent ended, is still open after one move past the child's own deadline")
					}
					if got := (contextEnding{child.Err(), context.Cause(child)}); got != row.want {
						t.Fatalf("the child ended %v, want the parent's %v", got, row.want)
					}
				})
			}
		})
	}
}

// The cancel of a fake deadline context returns when its fake parent's own parent, a context of the
// context package's, was cancelled just before and the fake parent has not ended yet: that end runs
// on context.AfterFunc's goroutine, which has not run on one processor. Directly under the parent
// and under a clock.WithShownDeadline view, as the listener nests them (cmd/listener/api.go and its
// WithShownTimeout calls): the deep review's guard of #12464 (its fixture review-unsettled.patch),
// against an end that waits for the end that called it.
func TestACancelUnderAnUnsettledFakeParentReturns(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	f := clocktest.New(epoch)
	for _, shape := range []struct {
		name  string
		under func(context.Context) (context.Context, func())
	}{
		{"directly", func(g context.Context) (context.Context, func()) { return g, func() {} }},
		{"under a clock.WithShownDeadline view", func(g context.Context) (context.Context, func()) {
			return clock.WithShownDeadline(g)
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			for try := range 50 {
				request, cancelRequest := context.WithCancel(t.Context())
				parent, cancelParent := f.WithTimeout(request, time.Hour)
				under, release := shape.under(parent)
				_, cancelChild := f.WithTimeout(under, time.Hour)
				cancelRequest()
				returned := make(chan struct{})
				go func() {
					defer close(returned)
					cancelChild()
				}()
				testwait.Receive(t, fmt.Sprintf("try %d: the child's cancel, after its parent's parent was cancelled", try), returned)
				release()
				cancelParent()
			}
		})
	}
}

// runtimeGOMAXPROCS sets runtime.GOMAXPROCS to n and returns the call that sets it back.
func runtimeGOMAXPROCS(n int) func() {
	old := runtime.GOMAXPROCS(n)
	return func() { runtime.GOMAXPROCS(old) }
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

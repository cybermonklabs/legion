package clocktest_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var epoch = time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)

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

type contextEnding struct{ err, cause error }

func (e contextEnding) String() string { return fmt.Sprintf("Err %v, Cause %v", e.err, e.cause) }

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

var fakeClockVariants = [...]struct {
	name string
	make func() (*clocktest.Fake, clock.Clock)
}{
	{"New", func() (*clocktest.Fake, clock.Clock) { f := clocktest.New(epoch); return f, f }},
	{"Held", func() (*clocktest.Fake, clock.Clock) { f := clocktest.Held(); return f, f }},
	{"WithNow", func() (*clocktest.Fake, clock.Clock) {
		f := clocktest.New(epoch)
		return f, clocktest.WithNow(f, f.Now)
	}},
}

// One advance past a parent's earlier deadline and its child's later deadline gives the child
// the parent's error and cause. On one processor, the context package's goroutine that watches
// the parent cannot run inside the advance. The test also covers:
//   - deadlines at the same moment: the parent's end wins.
//   - a context of the context package's between them: the child still takes the parent's.
//   - a grandparent's deadline before a parent's and a child's later than it: the grandparent's.
//   - a parent cancelled before the move: the child ends cancelled, not at its deadline.
//   - control: a child whose own deadline is the earlier one ends with its own cause.
func TestAParentsEarlierDeadlineEndsItsChildAcrossOneMove(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	parentCause, childCause := errors.New("the parent's earlier deadline"), errors.New("the child's later deadline")
	type ending = contextEnding
	type betweenKey struct{}
	ended := func(ctx context.Context) ending { return ending{ctx.Err(), context.Cause(ctx)} }
	for _, fakes := range fakeClockVariants {
		t.Run(fakes.name, func(t *testing.T) {
			f, c := fakes.make()
			for _, row := range []struct {
				name         string
				child        func(parent context.Context, start time.Time) (context.Context, context.CancelFunc)
				parentAt     time.Duration
				cancelParent bool
				want         ending
			}{
				{name: "the parent at 1m, the child at 2m", parentAt: time.Minute,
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
				{name: "the grandparent through a cancellable context at each level", parentAt: time.Minute,
					child: func(p context.Context, s time.Time) (context.Context, context.CancelFunc) {
						first, cancelFirst := context.WithCancel(p)
						parent, cancelParent := c.WithDeadlineCause(first, s.Add(3*time.Minute), errors.New("the middle deadline"))
						second, cancelSecond := context.WithCancel(parent)
						child, cancelChild := c.WithDeadlineCause(second, s.Add(2*time.Minute), childCause)
						return child, func() { cancelChild(); cancelSecond(); cancelParent(); cancelFirst() }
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

// A child under context.WithoutCancel, directly or under a WithValue, stays live after the fake
// parent's deadline or cancellation. The child's own timer stays armed and ends it with its
// own cause at its deadline.
func TestAChildWithoutCancelDetachedKeepsItsOwnDeadline(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	parentCause, childCause := errors.New("the parent's earlier deadline"), errors.New("the child's own deadline")
	type betweenKey struct{}
	for _, fakes := range fakeClockVariants {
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

// A child of a live fake parent arms its own deadline at its own moment: at the parent's deadline,
// after it (where context.WithDeadline would start no timer), and, the control, before it. A test
// that counts the bounds its code sets on the fake then sees each nested bound, and a bound set on
// another clock is missing from the count. The parent's earlier end still gives the child the
// parent's error and cause (TestAParentsEarlierDeadlineEndsItsChildAcrossOneMove).
func TestAChildOfALiveParentArmsItsOwnDeadline(t *testing.T) {
	for _, fakes := range fakeClockVariants {
		t.Run(fakes.name, func(t *testing.T) {
			f, c := fakes.make()
			for _, row := range []struct {
				name    string
				childAt time.Duration
			}{
				{"at the parent's deadline", time.Minute},
				{"after the parent's deadline", 2 * time.Minute},
				{"control: before the parent's deadline", 30 * time.Second},
			} {
				t.Run(row.name, func(t *testing.T) {
					start := c.Now()
					parent, cancelParent := c.WithDeadline(t.Context(), start.Add(time.Minute))
					defer cancelParent()
					_, cancelChild := c.WithDeadline(parent, start.Add(row.childAt))
					defer cancelChild()
					want := []time.Time{start.Add(time.Minute), start.Add(row.childAt)}
					slices.SortFunc(want, time.Time.Compare)
					if armed := f.Armed(); !slices.Equal(armed, want) {
						t.Fatalf("the fake holds %v armed, want the parent's and the child's own deadlines %v", armed, want)
					}
				})
			}
		})
	}
}

func TestAChildUnderAWithCancelOfAWithoutCancelEndsByItsOwnTimer(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	parentCause, childCause := errors.New("the parent's earlier deadline"), errors.New("the child's own deadline")
	for _, fakes := range fakeClockVariants {
		t.Run(fakes.name, func(t *testing.T) {
			f, c := fakes.make()
			for _, row := range []struct {
				name   string
				cancel bool
			}{
				{"the parent ending at its deadline", false},
				{"the parent ending by its cancel", true},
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
					f.Advance(90 * time.Second)
					if parent.Err() == nil {
						t.Fatal("control: the original parent did not end")
					}
					if err := child.Err(); err != nil {
						t.Fatalf("the detached child ended before its own deadline: %v, cause %v", err, context.Cause(child))
					}
					late, cancelLate := c.WithDeadlineCause(between, start.Add(2*time.Minute), childCause)
					defer cancelLate()
					if err := late.Err(); err != nil {
						t.Fatalf("a new detached child inherited the old parent's error: %v", err)
					}
					f.Advance(time.Minute)
					select {
					case <-done:
					default:
						t.Fatalf("the child's Done, read before the parent ended, is still open after one move past the child's own deadline")
					}
					if got, want := (contextEnding{child.Err(), context.Cause(child)}), (contextEnding{context.DeadlineExceeded, childCause}); got != want {
						t.Fatalf("the detached child ended %v, want its own deadline's %v", got, want)
					}
					if got, want := (contextEnding{late.Err(), context.Cause(late)}), (contextEnding{context.DeadlineExceeded, childCause}); got != want {
						t.Fatalf("the new detached child ended %v, want its own deadline's %v", got, want)
					}
				})
			}
		})
	}
}

func TestTheClockCancelsAStandardContextBeforeAdvanceReturns(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	type wrapperKey struct{}
	fake := clocktest.New(epoch)
	for range 30 {
		cause := errors.New("the fake parent's deadline")
		parent, cancelParent := fake.WithTimeoutCause(t.Context(), time.Minute, cause)
		child, cancelChild := context.WithCancel(context.WithValue(parent, wrapperKey{}, "value"))
		done := child.Done()
		fake.Advance(time.Minute)
		select {
		case <-done:
		default:
			t.Fatal("the standard child did not end in the fake parent's deadline")
		}
		if got, want := (contextEnding{child.Err(), context.Cause(child)}), (contextEnding{context.DeadlineExceeded, cause}); got != want {
			t.Fatalf("the standard child ended %v, want %v", got, want)
		}
		cancelChild()
		cancelParent()
	}
}

// Cancelling a child must return even when its fake parent has not processed cancellation of
// the outer context. This holds directly under the fake parent and under a
// clock.WithShownDeadline view.
func TestACancelUnderAnUnsettledFakeParentReturns(t *testing.T) {
	defer runtimeGOMAXPROCS(1)()
	cause := errors.New("the request was cancelled")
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
				request, cancelRequest := context.WithCancelCause(t.Context())
				parent, cancelParent := f.WithTimeout(request, time.Hour)
				under, release := shape.under(parent)
				child, cancelChild := f.WithTimeout(under, time.Hour)
				cancelRequest(cause)
				returned := make(chan struct{})
				go func() {
					defer close(returned)
					cancelChild()
				}()
				testwait.Receive(t, fmt.Sprintf("try %d: the child's cancel, after its parent's parent was cancelled", try), returned)
				if got, want := (contextEnding{child.Err(), context.Cause(child)}), (contextEnding{context.Canceled, cause}); got != want {
					t.Fatalf("try %d: cancellation ended the child %v, want the request's %v", try, got, want)
				}
				release()
				cancelParent()
			}
		})
	}
}

func runtimeGOMAXPROCS(n int) func() {
	old := runtime.GOMAXPROCS(n)
	return func() { runtime.GOMAXPROCS(old) }
}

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

// Arms counts each deadline armed on the fake, one that fires as it is armed among them, while
// Armed holds only the deadline still pending: a driver that reads Arms sees a wait of zero that
// Armed never shows.
func TestArmsCountsTimersThatFireAsTheyAreArmed(t *testing.T) {
	c := clocktest.New(epoch)
	c.NewTimer(time.Minute)
	c.NewTimer(0)

	if got := c.Arms(); got != 2 {
		t.Errorf("Arms() = %d, want 2", got)
	}
	want := []time.Time{epoch.Add(time.Minute)}
	if got := c.Armed(); !slices.Equal(got, want) {
		t.Errorf("Armed() = %v, want %v", got, want)
	}
}

// A fake that moves at each arm ends each wait on it as the wait is armed, one after another, and
// stands at the deadline of the last: a read's tries, which wait 1 s and then 2 s between them,
// take no time of the machine's, and the fake reads the 3 s they waited.
func TestAFakeThatMovesAtEachArmEndsEachWaitAtItsArm(t *testing.T) {
	c := clocktest.New(epoch)
	c.MoveAtEachArm(t)
	testwait.Returns(t, "two sleeps on a fake that moves at each arm", func() {
		for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
			if err := c.Sleep(context.Background(), wait); err != nil {
				t.Errorf("Sleep(%v) = %v, want nil", wait, err)
			}
		}
	})
	if got, want := c.Now(), epoch.Add(3*time.Second); !got.Equal(want) {
		t.Errorf("Now() = %v after the two sleeps, want %v", got, want)
	}
	if armed := c.Armed(); len(armed) != 0 {
		t.Errorf("Armed() = %v after the two sleeps, want none pending", armed)
	}
}

// A fake that moves at each arm stops at the test's cleanup though a timer keeps it moving: one
// whose function arms the timer again each time it runs, with the cleanup that stops the timer
// registered before the fake's, so the fake's cleanup runs first; and one whose function holds
// until the test lets it go, which the test does only after the subtest's cleanups. Each subtest's
// cleanups return, and nothing panics.
func TestAFakeThatMovesAtEachArmStopsAtTheCleanup(t *testing.T) {
	t.Run("a timer that arms itself again", func(t *testing.T) {
		c := clocktest.New(epoch)
		fired := make(chan struct{}, 1)
		var timer clock.Timer
		timer = c.AfterFunc(time.Second, func() {
			select {
			case fired <- struct{}{}:
			default:
			}
			timer.Reset(time.Second)
		})
		t.Cleanup(func() { timer.Stop() })
		c.MoveAtEachArm(t)
		testwait.Receive(t, "the timer that arms itself again to fire", fired)
	})
	release := make(chan struct{})
	t.Run("a timer whose function holds", func(t *testing.T) {
		c := clocktest.New(epoch)
		entered := make(chan struct{})
		c.AfterFunc(time.Second, func() {
			close(entered)
			<-release
		})
		c.MoveAtEachArm(t)
		testwait.Receive(t, "the timer whose function holds to fire", entered)
	})
	close(release)
}

// A move waits for each AfterFunc's function to return before it returns: the function here holds
// until the test lets it go, and the move is still in progress while it holds, however long the
// machine takes, and returns once it is let go.
func TestAMoveWaitsForTheFunctionItFired(t *testing.T) {
	c := clocktest.New(epoch)
	started, release := make(chan struct{}), make(chan struct{})
	c.AfterFunc(time.Second, func() {
		close(started)
		<-release
	})
	moved := make(chan struct{})
	go func() {
		defer close(moved)
		c.Advance(5 * time.Second)
	}()
	testwait.Receive(t, "the fired function to start", started)
	select {
	case <-moved:
		t.Fatal("the move returned while the function it fired still held")
	default:
	}
	close(release)
	testwait.Receive(t, "the move to return once its function returned", moved)
	if now := c.Now(); !now.Equal(epoch.Add(5 * time.Second)) {
		t.Errorf("after the move the fake reads %s, want %s", now, epoch.Add(5*time.Second))
	}
}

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

// A move StartMove started runs off the test goroutine, so a timer's function that waits for the
// test to act lets the test act while the move waits: StartMove returns while the function waits,
// and join returns once the function has returned and the move with it, with what the function did
// done and the fake at the move's target. A second join returns at once, as a cleanup's join after
// the row's own does. The negative controls: a StartMove that made the move on the caller's
// goroutine does not return while the function waits, and the wait for it fails; a join that
// returned before the move had finds the function's work undone; a join that took a value the move
// sent once waits for a second that never comes, and its second call fails.
func TestAStartedMoveIsJoinedOnceItsTimersFunctionReturns(t *testing.T) {
	c := clocktest.New(epoch)
	entered, release := make(chan struct{}), make(chan struct{})
	ran := false
	c.AfterFunc(time.Second, func() {
		close(entered)
		<-release
		ran = true
	})
	var join func(testing.TB)
	testwait.Returns(t, "StartMove to return while the move it started waits for the timer's function", func() {
		join = c.StartMove("the move past the timer due at 1s", epoch.Add(5*time.Second))
	})
	testwait.Receive(t, "the timer's function, which the started move fired, to start", entered)
	close(release)
	join(t)
	if !ran {
		t.Error("join returned before the timer's function had")
	}
	if now := c.Now(); !now.Equal(epoch.Add(5 * time.Second)) {
		t.Errorf("once join returned the fake reads %s, want the move's target %s", now, epoch.Add(5*time.Second))
	}
	join(t)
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

// AwaitArmedAt returns once a timer due at the one deadline it names is pending, whatever else is
// pending beside it: here a timer due earlier, and the one it waits for, armed on a goroutine of
// its own. It returns the deadlines pending at that reading, both of them, earliest first.
func TestAwaitArmedAtWaitsForItsOneDeadline(t *testing.T) {
	c := clocktest.New(epoch)
	c.AfterFunc(time.Minute, func() {})
	go c.AfterFunc(2*time.Minute, func() {})

	held := c.AwaitArmedAt(t, "the timer armed on a goroutine of its own", epoch.Add(2*time.Minute))
	want := []time.Time{epoch.Add(time.Minute), epoch.Add(2 * time.Minute)}
	if !slices.Equal(held, want) {
		t.Fatalf("AwaitArmedAt returned %v, want %v", held, want)
	}
	if armed := c.Armed(); !slices.Equal(armed, want) {
		t.Fatalf("armed once AwaitArmedAt returned: %v, want %v", armed, want)
	}
}

// AwaitArmedCountAt returns only once as many timers as it names are pending at its one deadline,
// whatever else is pending beside them: here a timer due elsewhere, and two due at the deadline, the
// second armed on a goroutine of its own. It returns the deadlines pending at that reading, all
// three, earliest first; a wait that returned at the first timer due there, or once two timers of
// any deadline were pending, would return the deadline once.
func TestAwaitArmedCountAtWaitsForEveryTimerAtItsDeadline(t *testing.T) {
	c := clocktest.New(epoch)
	at := epoch.Add(2 * time.Minute)
	c.AfterFunc(time.Minute, func() {})
	c.AfterFunc(2*time.Minute, func() {})
	go c.AfterFunc(2*time.Minute, func() {})

	held := c.AwaitArmedCountAt(t, "the two timers at the deadline", at, 2)
	want := []time.Time{epoch.Add(time.Minute), at, at}
	if !slices.Equal(held, want) {
		t.Fatalf("AwaitArmedCountAt returned %v, want %v", held, want)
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

// A deadline WithDeadline takes is a moment as Now reads it, every step of StepWall in it, so on a
// fake whose wall was stepped, forward or back, a deadline a minute past Now is armed a minute past
// the fake's own moment and ends once the fake has moved a minute, as context.WithDeadline's ends
// once the monotonic clock has, whatever the wall clock did. A deadline of the moment Now reads has
// passed, and its context is ended before it is returned, as context.WithDeadline's is.
func TestADeadlineContextOnASteppedFakeEndsAsTheRealClocksWould(t *testing.T) {
	for _, step := range []time.Duration{time.Hour, -2 * time.Hour} {
		c := clocktest.New(epoch)
		c.StepWall(step)
		ctx, cancel := c.WithDeadline(context.Background(), c.Now().Add(time.Minute))
		defer cancel()
		if armed := c.Armed(); !slices.Equal(armed, []time.Time{epoch.Add(time.Minute)}) {
			t.Errorf("after a step of %v, armed for a deadline a minute past Now: %v, want a minute past the fake's own moment, %s", step, armed, epoch.Add(time.Minute))
		}
		c.Advance(time.Minute - time.Nanosecond)
		if err := ctx.Err(); err != nil {
			t.Errorf("after a step of %v the context ended with %v before the fake had moved a minute", step, err)
		}
		c.Advance(time.Nanosecond)
		select {
		case <-ctx.Done():
		default:
			t.Errorf("after a step of %v the context was not done once the fake had moved a minute", step)
		}
		if err, cause := ctx.Err(), context.Cause(ctx); err != context.DeadlineExceeded || cause != context.DeadlineExceeded {
			t.Errorf("after a step of %v the context ended with %v (cause %v), want context.DeadlineExceeded for both", step, err, cause)
		}

		now, cancelNow := c.WithDeadline(context.Background(), c.Now())
		defer cancelNow()
		if err, cause := now.Err(), context.Cause(now); err != context.DeadlineExceeded || cause != context.DeadlineExceeded {
			t.Errorf("after a step of %v a deadline of the moment Now reads gave a context ended with %v (cause %v), want context.DeadlineExceeded for both", step, err, cause)
		}
		if armed := c.Armed(); len(armed) != 0 {
			t.Errorf("after a step of %v armed once every deadline context ended: %v, want nothing", step, armed)
		}
	}
}

// ResetAt arms a timer again for an instant and says whether it was armed: an instant ahead is
// armed there, and a move to it fires the timer; an instant the fake has passed fires it at once,
// sending the fake's present as a Reset of zero or less does, and no receive after it reads a value
// the timer sent before it. The instant is a moment as Now reads it, so on a fake whose wall was
// stepped the timer lands where a Reset to it from Now would, and the fake's Now fires it at once.
func TestResetAtArmsTheTimerForItsInstant(t *testing.T) {
	c := clocktest.New(epoch)
	timer := c.NewTimer(time.Minute)
	at := epoch.Add(30 * time.Second)
	if !timer.ResetAt(at) {
		t.Error("ResetAt of an armed timer reported it was not armed")
	}
	if armed := c.Armed(); !slices.Equal(armed, []time.Time{at}) {
		t.Errorf("armed after ResetAt: %v, want its instant only, %s", armed, at)
	}
	c.Advance(at.Sub(epoch) - time.Nanosecond)
	if got := len(timer.C()); got != 0 {
		t.Errorf("a move to just before the instant fired the timer: its channel holds %d values", got)
	}
	c.Advance(time.Nanosecond)
	if got := testwait.Receive(t, "the send of the timer ResetAt armed, once a move reached its instant", timer.C()); !got.Equal(at) {
		t.Errorf("the timer ResetAt armed sent %s, want its instant, %s", got, at)
	}

	// The timer fires at the next instant, a minute on, and nobody receives what it sent; the fake
	// stands half a minute past it when ResetAt is asked for an instant behind it.
	if timer.ResetAt(at.Add(time.Minute)) {
		t.Error("ResetAt of a fired timer reported it armed")
	}
	c.Advance(90 * time.Second)
	present := c.Now()
	if timer.ResetAt(epoch) {
		t.Error("ResetAt of a fired timer reported it armed")
	}
	if armed := c.Armed(); len(armed) != 0 {
		t.Errorf("armed after a ResetAt of an instant the fake has passed: %v, want nothing pending", armed)
	}
	if got := testwait.Receive(t, "the send of the timer ResetAt asked for an instant the fake has passed", timer.C()); !got.Equal(present) {
		t.Errorf("the timer ResetAt asked for a passed instant sent %s, want the fake's present, %s, and not what it sent before", got, present)
	}
	select {
	case got := <-timer.C():
		t.Errorf("a second receive after ResetAt read %s, a value sent before it", got)
	default:
	}

	stepped := clocktest.New(epoch)
	stepped.StepWall(time.Hour)
	timer = stepped.NewTimer(time.Hour)
	if !timer.ResetAt(stepped.Now().Add(time.Minute)) {
		t.Error("ResetAt of an armed timer on a stepped fake reported it was not armed")
	}
	if armed := stepped.Armed(); !slices.Equal(armed, []time.Time{epoch.Add(time.Minute)}) {
		t.Errorf("armed after ResetAt of a minute past Now on a fake stepped an hour: %v, want %s, where Reset of a minute arms", armed, epoch.Add(time.Minute))
	}
	if !timer.ResetAt(stepped.Now()) {
		t.Error("ResetAt of an armed timer on a stepped fake reported it was not armed")
	}
	if got := len(timer.C()); got != 1 {
		t.Errorf("ResetAt of the moment Now reads on a stepped fake left %d values on the channel, want its firing", got)
	}
}

// StepWall moves what Now reads, forward and back, and fires no timer: the timers stay on the
// fake's own moment, as Go's run on the monotonic clock whatever the wall clock does, and fire
// when a move of that moment reaches them. What a channel timer sends carries the steps, as Go's
// sends the moment it fell due read on the wall clock as it sends (time.sendTime): both the timer
// a move fires and one armed for a moment the fake has already reached, which fires as it is armed.
func TestStepWallMovesNowAndFiresNoTimer(t *testing.T) {
	c := clocktest.New(epoch)
	channel := c.NewTimer(time.Minute)
	ran := false
	c.AfterFunc(time.Minute, func() { ran = true })
	pending := []time.Time{epoch.Add(time.Minute), epoch.Add(time.Minute)}

	for _, step := range []struct {
		by   time.Duration
		want time.Time
	}{{time.Hour, epoch.Add(time.Hour)}, {-2 * time.Hour, epoch.Add(-time.Hour)}} {
		c.StepWall(step.by)
		if now := c.Now(); !now.Equal(step.want) {
			t.Errorf("after a step of %v the fake reads %s, want %s", step.by, now, step.want)
		}
		if armed := c.Armed(); !slices.Equal(armed, pending) {
			t.Errorf("after a step of %v armed: %v, want the timers where they were, %v", step.by, armed, pending)
		}
		if got := len(channel.C()); got != 0 || ran {
			t.Errorf("a step of %v fired a timer: the channel holds %d values, the AfterFunc ran %t", step.by, got, ran)
		}
	}

	c.Advance(time.Minute)
	stepped := epoch.Add(-time.Hour + time.Minute)
	if got := testwait.Receive(t, "the channel timer's send once the fake's own moment reached it", channel.C()); !got.Equal(stepped) {
		t.Errorf("the channel timer sent %s, want its deadline plus the steps, %s", got, stepped)
	}
	if got := testwait.Receive(t, "the send of a channel timer armed for the moment the fake has reached", c.NewTimer(0).C()); !got.Equal(stepped) {
		t.Errorf("a channel timer armed for the fake's present sent %s, want that moment plus the steps, %s", got, stepped)
	}
	if !ran {
		t.Error("the AfterFunc did not run once the fake's own moment reached it")
	}
	if now := c.Now(); !now.Equal(stepped) {
		t.Errorf("after the move the fake reads %s, want its moment plus the steps, %s", now, stepped)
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

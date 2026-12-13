package testwait

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// waitsClock is the time the waits here read and arm their timer by: the wall clock, until a child
// test binary gives them a clock it moves itself (stepClock) once its setup has reported done
// (SetUpDone). A wait's margin then passes at a step the child takes, never at a moment a loaded
// machine moves, and the child's verdict follows from what its waits did, not from how long the
// machine took to do it.
type waitsClock interface {
	// Now is the time now.
	Now() time.Time
	// Timer returns a channel that receives once at has come, and the function that releases it.
	Timer(at time.Time) (<-chan time.Time, func() bool)
}

// clockBox holds a waitsClock, so that one atomic pointer can hold the wall clock and a step clock
// alike (clock).
type clockBox struct{ waitsClock }

// clock holds the waitsClock of this binary: the wall clock from the package's init, and a step
// clock while a child holds one (useStepClock), which SetUpDone gives it. Goroutines a fixture
// started before the child took its step clock read the clock beside the goroutine that stores it,
// and beside the cleanup that stores the wall clock back, and the package cannot count on anything
// of the caller's to order the two, so every read loads it (currentClock) and every change stores it.
var clock atomic.Pointer[clockBox]

func init() { clock.Store(&clockBox{wallClock{}}) }

// currentClock is the clock the waits of this binary read now.
func currentClock() waitsClock { return clock.Load().waitsClock }

// wallClock is the time as the machine keeps it.
type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Timer(at time.Time) (<-chan time.Time, func() bool) {
	timer := time.NewTimer(time.Until(at))
	return timer.C, timer.Stop
}

// Now is the time on the clock the waits of this binary read: the wall clock's, or, in a child that
// took SetUpDone, its step clock's, which stands at the waits' give-up and moves only at the
// child's own steps. A fixture that keeps a span or a deadline of its own reads its start here
// (Within).
func Now() time.Time { return currentClock().Now() }

// Stepped reports whether the waits of this binary read a step clock (SetUpDone), on which nothing
// the machine does moves the time. A fixture whose span another library keeps for it on the wall
// clock, such as nats.go's bound on a request, keeps that span on the waits' clock instead
// (Within) while they read one.
func Stepped() bool {
	_, stepped := currentClock().(*stepClock)
	return stepped
}

// Within waits for one receive from ch for d on the clock the waits read, and returns what it
// received and whether a value came. It is no wait of a test's own, which takes no span (Receive):
// it is for a span a fixture keeps of its own, a hang guard on a call or a stand-in's latency, so
// that on a child's step clock (SetUpDone) the span passes on that clock, in its moment's order
// among the timers armed there, as on the wall clock it passes on the wall clock's. A span that
// would end past the test binary's deadline on a step clock ends the binary there, as go test's
// alarm would.
func Within[T any](ch <-chan T, d time.Duration) (T, bool) {
	waits := currentClock()
	expired, stop := waits.Timer(waits.Now().Add(d))
	defer stop()
	return received(ch, expired)
}

// Pause holds its caller for d on the clock the waits read (Within): the latency of a stand-in that
// answers late on purpose.
func Pause(d time.Duration) { Within[struct{}](nil, d) }

// stepClock is the clock a child test binary gives the waits here (waitsClock). Its time moves only
// when a timer armed on it fires, which moves it to the timer's moment when that is later. A timer
// fires only once a wait is blocked on a timer in received and no timer still pending is due
// before it (fireOnceWaited): timers fire in the order of their moments, as the wall clock's do, so
// a stand-in that answers on this clock answers before a bound due after it ends; a wait that gives
// up without waiting never gets its tick, and a value that came before the wait blocked is taken
// first. Its deadline, the test binary's own (SetUpDone), ends the binary as go test's alarm would
// once the next timer to fire is due past it. Its lock lets a wait on a goroutine other than the
// test's, such as a hook's, read it beside the test goroutine.
type stepClock struct {
	mu  sync.Mutex
	now time.Time
	// deadline is the test binary's deadline on this clock, past which no timer of it fires
	// (alarm). It is set when the clock is made (useStepClock) and never changes, so it is read
	// without the lock.
	deadline time.Time
	timers   []*stepTimer
}

// stepTimer is a timer armed on a stepClock: the moment it was armed for, its channel, whether it
// fired, and whether it was stopped. quit, closed by the timer's stop, ends the goroutine that
// would fire it.
type stepTimer struct {
	at      time.Time
	fired   chan time.Time
	sent    bool
	stopped bool
	quit    chan struct{}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) Timer(at time.Time) (<-chan time.Time, func() bool) {
	timer := &stepTimer{at: at, fired: make(chan time.Time, 1), quit: make(chan struct{})}
	c.mu.Lock()
	c.timers = append(c.timers, timer)
	c.mu.Unlock()
	go c.fireOnceWaited(timer)
	return timer.fired, func() bool {
		c.mu.Lock()
		timer.stopped = true
		c.mu.Unlock()
		close(timer.quit)
		return false
	}
}

// fireOnceWaited fires timer, moving c's time to its moment when that is later, once a goroutine of
// this binary is blocked in received's select on its timer (blockedInAWait) and no other timer
// still pending on c is due before it. It asks at the package's pace until then, and ends without
// firing once the timer is stopped: a wait that returned without waiting has stopped it. It reads
// the stop again after it found a wait blocked, so a timer whose wait returned while it read the
// stacks does not fire for the next wait. A timer due past c's deadline that would fire next panics
// as go test's alarm does (alarm): the binary's deadline comes first.
func (c *stepClock) fireOnceWaited(timer *stepTimer) {
	for {
		select {
		case <-timer.quit:
			return
		default:
		}
		if blockedInAWait() {
			c.mu.Lock()
			switch {
			case timer.stopped:
				c.mu.Unlock()
				return
			case c.earlierThan(timer):
				c.mu.Unlock()
			case timer.at.After(c.deadline):
				c.mu.Unlock()
				alarm(c.deadline, timer.at)
			default:
				if timer.at.After(c.now) {
					c.now = timer.at
				}
				timer.sent = true
				c.mu.Unlock()
				timer.fired <- timer.at
				return
			}
		}
		time.Sleep(pace)
	}
}

// earlierThan reports whether a timer of c that is neither fired nor stopped is due before timer.
// The caller holds c's lock.
func (c *stepClock) earlierThan(timer *stepTimer) bool {
	for _, other := range c.timers {
		if other != timer && !other.sent && !other.stopped && other.at.Before(timer.at) {
			return true
		}
	}
	return false
}

// alarm ends the test binary as go test's alarm does, with a panic whose text begins as the alarm's
// ("test timed out"), for a step clock that came to the binary's deadline before a timer due at at.
func alarm(deadline, at time.Time) {
	panic(fmt.Sprintf("test timed out: the step clock came to the test binary's deadline, %s, before a timer due at %s (%s past it)",
		deadline.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), at.Sub(deadline)))
}

// useStepClock gives the waits of this test binary a stepClock whose time is now and whose
// deadline, the test binary's on that clock, is deadline, until t ends.
func useStepClock(t testing.TB, now, deadline time.Time) {
	clock.Store(&clockBox{&stepClock{now: now, deadline: deadline}})
	t.Cleanup(func() { clock.Store(&clockBox{wallClock{}}) })
}

// waitFrame is how a goroutine's stack names received, the function of this package whose select
// on a wait's timer Receive, ReceiveInHelper, UntilChanged and Returns wait in, after this package's
// path.
var waitFrame = packagePrefix + "received["

// blockedInAWait reports whether a goroutine of this binary is blocked in received's select on its
// timer: its state is a select, and waitFrame is a frame of its stack, the first or any below it. A
// goroutine blocked in another wait (Eventually, Next, Span, Quiet) does not count. runtime.Stack
// forces its own traceback level, so GOTRACEBACK cannot hide the frames; a Go release that renamed
// received's frame or the select's state would, and then a child's timer would never fire: the
// child's wait then runs into the child's -timeout, which its parent gives as a hang guard
// (RunChild), and the parent fails naming it. The stacks are read whole, in a buffer grown until
// they fit, so a binary with many goroutines, a database pool's among them, still has the waiting
// one read.
func blockedInAWait() bool {
	buffer := make([]byte, 1<<20)
	for {
		if n := runtime.Stack(buffer, true); n < len(buffer) {
			buffer = buffer[:n]
			break
		}
		buffer = make([]byte, 2*len(buffer))
	}
	for _, stack := range strings.Split(string(buffer), "\n\n") {
		header, frames, _ := strings.Cut(stack, "\n")
		if strings.Contains(header, " [select") && strings.Contains(frames, waitFrame) {
			return true
		}
	}
	return false
}

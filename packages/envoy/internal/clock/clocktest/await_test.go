package clocktest_test

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// awaitChildGuard is the -timeout TestAWaitForATimerNoOneArmsGivesUpByName gives its child, a hang
// guard only (testwait.RunChild). Each wait of the child runs in a synctest bubble, whose give-up
// is the margin (30 s) short of what the child's deadline left as the bubble began, and whose clock
// moves to that give-up once nothing else in the bubble can run, so the child gives up in no wall
// time to speak of: the parent row took 0.01 s to 0.1 s, child included, on a 2-CPU pod, and 0.02 s
// to 0.05 s under -race. A minute is the margin and 30 s more for the child to start and reach its
// last bubble; a bubble begun later would give up as it began, which fails the row by name.
const awaitChildGuard = time.Minute

// A wait on what is armed whose timer no one arms waits on the fake's signal until the end of the
// wait the tests share, and fails its row there by name, with what its last reading saw: AwaitArmed,
// AwaitArmedAt, AwaitArmedCountAt and AwaitArmedWhere each, in a child of this binary
// (TestAWaitForATimerNoOneArmsChild). Each of the child's waits runs in a synctest bubble, and
// another goroutine of the bubble logs that the wait was still waiting once every other goroutine
// of the bubble had blocked; the bubble's clock then moves to the wait's end, its one timer, where
// the wait reads once more, writes its line to stderr and fails the child's row with the same text.
// A wait that gave up at its first reading, before its end, logs no such line; one that never gave
// up holds the child to its guard; one that gave up with another text writes no line the row reads.
func TestAWaitForATimerNoOneArmsGivesUpByName(t *testing.T) {
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], awaitChildGuard, "^TestAWaitForATimerNoOneArmsChild$", childEnv+"=1")
	if err == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s\nstderr:\n%s", stdout, stderr)
	}
	for _, text := range []string{stdout, stderr} {
		if strings.Contains(text, "panic:") || strings.Contains(text, "WARNING: DATA RACE") {
			t.Fatalf("the child panicked or raced rather than failing its rows by name:\n%s\nstderr:\n%s", stdout, stderr)
		}
	}
	name, fake := "testwait: TestAWaitForATimerNoOneArmsChild/", ", the fake at 2026-09-22 12:00:00 +0000 UTC"
	ending := " 30s before the test binary's deadline; last read: "
	for _, row := range []struct{ wait, line string }{
		{"AwaitArmed", name + "await_armed: gave up waiting for a timer no one arms (at least 1 timers armed on the fake clock)" + ending + "no timer armed" + fake},
		{"AwaitArmedAt", name + "await_armed_at: gave up waiting for a timer no one arms armed for 2026-09-22T12:02:00Z" + ending + "1 timers armed, due at [2026-09-22 12:01:00 +0000 UTC]" + fake},
		{"AwaitArmedCountAt", name + "await_armed_count_at: gave up waiting for a second timer no one arms armed 2 times for 2026-09-22T12:02:00Z" + ending + "1 timers armed, due at [2026-09-22 12:02:00 +0000 UTC]" + fake},
		{"AwaitArmedWhere", name + "await_armed_where: gave up waiting for a timer no one arms, due after the one pending" + ending + "1 timers armed, due at [2026-09-22 12:01:00 +0000 UTC]" + fake},
	} {
		if waiting := row.wait + " was still waiting once every other goroutine of its bubble had blocked"; !strings.Contains(stdout, waiting) {
			t.Errorf("the child did not log %q: %s gave up before its end; its output:\n%s", waiting, row.wait, stdout)
		}
		if !slices.Contains(strings.Split(stderr, "\n"), row.line) {
			t.Errorf("the child wrote no stderr line %q; its stderr:\n%s", row.line, stderr)
		}
		if !strings.Contains(stdout, row.line+"\n") {
			t.Errorf("the child failed no row with %q; its output:\n%s", row.line, stdout)
		}
	}
}

// Each wait on what is armed returns at the arm itself, with no pace between: the row waits in a
// synctest bubble, and another goroutine of the bubble arms the timer once the wait has read the
// fake and blocked (synctest.Wait), then parks after the arm until every other goroutine of the
// bubble has blocked again, which comes before the bubble's clock can move. By then the wait has
// returned, and the row reads that from the goroutine once the wait has: the wait woke at the arm.
// A wait that read the fake again only at a pace would still be asleep there, since the bubble's
// clock moves only once that goroutine too has blocked, and one that missed the arm's signal would
// still be waiting for its end; each fails its row by name, once the bubble's clock has moved past
// the pace or to the end and the wait has returned. Each wait's answer is the reading that held at
// the arm, every deadline pending then, earliest first, a timer due elsewhere or one already due at
// the deadline among them.
func TestAWaitOnWhatIsArmedReturnsAtTheArm(t *testing.T) {
	at := epoch.Add(2 * time.Minute)
	for _, row := range []struct {
		name string
		// pending is what is armed before the wait begins; arm is the arm the wait waits for.
		pending, arm time.Duration
		wait         func(t testing.TB, c *clocktest.Fake) []time.Time
		want         []time.Time
	}{
		{"await armed", 0, time.Minute, func(t testing.TB, c *clocktest.Fake) []time.Time {
			return c.AwaitArmed(t, "the timer armed once the wait waits", 1)
		}, []time.Time{epoch.Add(time.Minute)}},
		{"await armed at", time.Minute, 2 * time.Minute, func(t testing.TB, c *clocktest.Fake) []time.Time {
			return c.AwaitArmedAt(t, "the timer armed once the wait waits", at)
		}, []time.Time{epoch.Add(time.Minute), at}},
		{"await armed count at", 2 * time.Minute, 2 * time.Minute, func(t testing.TB, c *clocktest.Fake) []time.Time {
			return c.AwaitArmedCountAt(t, "the second timer, armed once the wait waits", at, 2)
		}, []time.Time{at, at}},
		{"await armed where", time.Minute, 2 * time.Minute, func(t testing.TB, c *clocktest.Fake) []time.Time {
			return c.AwaitArmedWhere(t, "the timer armed once the wait waits, due after the one pending", func(armed []time.Time) bool {
				return slices.ContainsFunc(armed, epoch.Add(time.Minute).Before)
			})
		}, []time.Time{epoch.Add(time.Minute), at}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				c := clocktest.New(epoch)
				if row.pending != 0 {
					c.AfterFunc(row.pending, func() {})
				}
				returned := make(chan struct{})
				atTheArm := make(chan bool, 1)
				go func() {
					synctest.Wait()
					c.AfterFunc(row.arm, func() {})
					atTheArm <- closedOnceBlocked(returned)
				}()
				got := row.wait(t, c)
				close(returned)
				if !testwait.Receive(t, "the arming goroutine's reading, after the arm, of whether the wait had returned", atTheArm) {
					t.Error("the wait had not returned once the goroutine that armed its timer, and every other goroutine of the bubble, had blocked after the arm: it did not wake at the arm")
				}
				if !slices.Equal(got, row.want) {
					t.Errorf("the wait returned %v, want %v: every deadline pending at the arm, earliest first", got, row.want)
				}
			})
		})
	}
}

// An arm that races the wait's reading of the fake wakes the wait too. In each of 100 rounds, in a
// synctest bubble, a goroutine is running before the row's wait begins, spins until the wait reads
// the fake (the held fake's wall clock, which the reading reads under the fake's lock, says when),
// and arms the timer at once, so the arm takes the lock as the reading lets it go; it then parks
// until every other goroutine of the bubble has blocked, which comes before the bubble's clock can
// move, and reads then whether the wait has returned, as TestAWaitOnWhatIsArmedReturnsAtTheArm's
// goroutine does. The wait takes the fake's signal under the hold of the lock its reading takes, so
// the arm closes the channel the wait then waits on. A wait that took the signal in a hold of its
// own after its check misses an arm that lands between the two, and waits for its end: the round
// in which the arm lands there fails the row by name, once the bubble's clock has moved to that
// end. Nothing the row holds makes the arm land there, so the rounds give it the chances; the
// arming goroutine's spin, on a processor of its own, is what makes them likely.
func TestAnArmThatRacesTheWaitsReadingWakesIt(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		for round := range 100 {
			var running, read atomic.Bool
			c := clocktest.HeldOn(func() time.Time {
				read.Store(true)
				return epoch
			})
			returned := make(chan struct{})
			atTheArm := make(chan bool, 1)
			go func() {
				running.Store(true)
				for !read.Load() {
				}
				c.AfterFunc(time.Minute, func() {})
				atTheArm <- closedOnceBlocked(returned)
			}()
			for !running.Load() {
				runtime.Gosched()
			}
			c.AwaitArmed(t, "the timer armed as the wait reads the fake", 1)
			close(returned)
			if !testwait.Receive(t, "the arming goroutine's reading, after the arm, of whether the wait had returned", atTheArm) {
				t.Fatalf("round %d: the wait had not returned once the goroutine that armed its timer as the wait read the fake, and every other goroutine of the bubble, had blocked after the arm: it missed the arm's signal", round)
			}
		}
	})
}

// closedOnceBlocked parks its goroutine until every other goroutine of its bubble has blocked, which
// comes before the bubble's clock can move, and reports whether returned was closed by then: the
// reading, after an arm, of whether the wait on it had already returned.
func closedOnceBlocked(returned <-chan struct{}) bool {
	synctest.Wait()
	select {
	case <-returned:
		return true
	default:
		return false
	}
}

// TestAWaitForATimerNoOneArmsChild is the child of TestAWaitForATimerNoOneArmsGivesUpByName: each
// row waits in a synctest bubble (testwait.Bubble) for a timer no one arms, beside a timer due
// elsewhere where the wait looks for one deadline or for one after it, or beside one fewer at its
// deadline than it counts, and so fails at the shared wait's end. Another goroutine of the bubble
// logs, once every other goroutine of the bubble has blocked, that the wait was still waiting. It
// runs only when the parent re-executes this binary.
func TestAWaitForATimerNoOneArmsChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestAWaitForATimerNoOneArmsGivesUpByName")
	}
	at := epoch.Add(2 * time.Minute)
	for _, row := range []struct {
		name, wait string
		// pending is what is armed before the wait begins, or nothing.
		pending time.Duration
		await   func(t testing.TB, c *clocktest.Fake)
	}{
		{"await armed", "AwaitArmed", 0, func(t testing.TB, c *clocktest.Fake) { c.AwaitArmed(t, "a timer no one arms", 1) }},
		{"await armed at", "AwaitArmedAt", time.Minute, func(t testing.TB, c *clocktest.Fake) { c.AwaitArmedAt(t, "a timer no one arms", at) }},
		{"await armed count at", "AwaitArmedCountAt", 2 * time.Minute, func(t testing.TB, c *clocktest.Fake) {
			c.AwaitArmedCountAt(t, "a second timer no one arms", at, 2)
		}},
		{"await armed where", "AwaitArmedWhere", time.Minute, func(t testing.TB, c *clocktest.Fake) {
			c.AwaitArmedWhere(t, "a timer no one arms, due after the one pending", func(armed []time.Time) bool {
				return slices.ContainsFunc(armed, epoch.Add(time.Minute).Before)
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				c := clocktest.New(epoch)
				if row.pending != 0 {
					c.AfterFunc(row.pending, func() {})
				}
				ended := make(chan struct{})
				go func() {
					synctest.Wait()
					select {
					case <-ended:
						t.Errorf("%s had ended once every other goroutine of its bubble had blocked: it gave up before its end", row.wait)
					default:
						t.Logf("%s was still waiting once every other goroutine of its bubble had blocked", row.wait)
					}
				}()
				defer close(ended)
				row.await(t, c)
			})
		})
	}
}

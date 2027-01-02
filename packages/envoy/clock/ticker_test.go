package clock_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

var gridStart = time.Date(2026, 9, 22, 12, 0, 50, 0, time.UTC)

func at(minute, second int) time.Time { return time.Date(2026, 9, 22, 12, minute, second, 0, time.UTC) }

func sent(t *testing.T, ticks *clock.Ticker, what string) time.Time {
	t.Helper()
	select {
	case fired := <-ticks.C():
		return fired
	default:
		t.Fatalf("%s: the ticker's channel holds no tick", what)
		return time.Time{}
	}
}

func requireArmed(t *testing.T, fake *clocktest.Fake, what string, want ...time.Time) {
	t.Helper()
	if armed := fake.Armed(); !slices.Equal(armed, want) {
		t.Errorf("%s: armed %v, want %v", what, armed, want)
	}
}

func requireFired(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s: handed %s, want %s, the moment it fired", what, got.Format(time.TimeOnly), want.Format(time.TimeOnly))
	}
}

func TestATickerHandsEachTickTheMomentItFired(t *testing.T) {
	fake := clocktest.New(gridStart)
	ticks := clock.NewTicker(fake, time.Minute, false)
	defer ticks.Stop()
	requireArmed(t, fake, "the first tick, one interval in", at(1, 50))

	fake.Set(at(1, 50))
	requireFired(t, "the first tick", sent(t, ticks, "the first tick"), at(1, 50))
	if taken := ticks.Took(); !taken.Equal(at(1, 50)) {
		t.Errorf("Took read %s, want the fake's moment as the loop took the tick, 12:01:50", taken.Format(time.TimeOnly))
	}
	fake.Set(at(3, 5))
	requireArmed(t, fake, "the work of the first tick, before Next")
	ticks.Next()
	requireArmed(t, fake, "Next once the work overran the next tick, which fell due as it ran")
	const overrun = "the tick the first one's work overran, at once after it"
	requireFired(t, overrun, sent(t, ticks, overrun), at(2, 50))
	ticks.Took()
	ticks.Next()
	requireArmed(t, fake, "the tick after the overrun, on the grid", at(3, 50))

	fake.Set(at(3, 50))
	fake.Set(at(5, 5))
	const late = "the tick at 12:03:50, taken at 12:05:05"
	requireFired(t, late, sent(t, ticks, late), at(3, 50))
	ticks.Took()
	requireArmed(t, fake, "the late tick's work, before Next")
	ticks.Next()
	requireArmed(t, fake, "the tick after the late one, the grid moment it waited past dropped", at(5, 50))
}

func TestTwoTickersOnOneGridBucketATickInThePeriodItFiredIn(t *testing.T) {
	fake := clocktest.New(gridStart)
	first := clock.NewTicker(fake, time.Minute, false)
	defer first.Stop()
	second := clock.NewTicker(fake, time.Minute, false)
	defer second.Stop()
	requireArmed(t, fake, "both processes' first ticks", at(1, 50), at(1, 50))

	fake.Set(at(1, 50))
	onTime := sent(t, first, "the first process's tick, taken at once")
	first.Took()
	first.Next()
	fake.Set(at(2, 5))
	taken := sent(t, second, "the second process's tick, taken at 12:02:05")
	second.Took()
	second.Next()
	for _, tick := range []struct {
		what string
		got  time.Time
	}{{"the first process's tick, taken at once", onTime}, {"the second process's tick, taken at 12:02:05", taken}} {
		requireFired(t, tick.what, tick.got, at(1, 50))
		if period := tick.got.Truncate(time.Minute); !period.Equal(at(1, 0)) {
			t.Errorf("%s: falls in the minute at %s, want 12:01:00, the minute it fired in", tick.what, period.Format(time.TimeOnly))
		}
	}
	requireArmed(t, fake, "both processes' next ticks, on the one grid", at(2, 50), at(2, 50))

	started := clock.NewTicker(fake, time.Minute, true)
	defer started.Stop()
	requireFired(t, "the first tick of a ticker started at start", sent(t, started, "the first tick of a ticker started at start"), at(2, 5))
	requireArmed(t, fake, "the first tick of a ticker started at start, before Next", at(2, 50), at(2, 50))
	started.Took()
	started.Next()
	requireArmed(t, fake, "the tick after the start, one interval on", at(2, 50), at(2, 50), at(3, 5))
}

type movesAfterRead struct {
	*clocktest.Fake
	move time.Duration
}

func (c *movesAfterRead) Now() time.Time {
	now := c.Fake.Now()
	if move := c.move; move != 0 {
		c.move = 0
		c.Fake.Advance(move)
	}
	return now
}

func TestATickerArmsItsNextTickOnTheGridWhenTheClockMovesWhileNextArms(t *testing.T) {
	for _, atStart := range []bool{false, true} {
		t.Run(fmt.Sprintf("atStart=%t", atStart), func(t *testing.T) {
			fake := &movesAfterRead{Fake: clocktest.New(gridStart)}
			ticks := clock.NewTicker(fake, time.Minute, atStart)
			defer ticks.Stop()
			first := gridStart
			if !atStart {
				first = at(1, 50)
				fake.Set(first)
			}
			requireFired(t, "the first tick", sent(t, ticks, "the first tick"), first)
			ticks.Took()
			fake.move = time.Second
			ticks.Next()
			if !fake.Now().Equal(first.Add(time.Second)) {
				t.Fatalf("the fake stands at %s after Next, want %s: the move between Next's reading and its arm did not happen", fake.Now().Format(time.TimeOnly), first.Add(time.Second).Format(time.TimeOnly))
			}
			requireArmed(t, fake.Fake, "the tick after a move between Next's reading of the clock and its arm", first.Add(time.Minute))
		})
	}
}

type firesAfterCreate struct {
	*clocktest.Fake
	move time.Duration
}

func (c *firesAfterCreate) moved() {
	if move := c.move; move != 0 {
		c.move = 0
		c.Fake.Advance(move)
	}
}

func (c *firesAfterCreate) NewTimer(d time.Duration) clock.Timer {
	timer := c.Fake.NewTimer(d)
	c.moved()
	return timer
}

func (c *firesAfterCreate) NewTimerAt(at time.Time) clock.Timer {
	timer := c.Fake.NewTimerAt(at)
	c.moved()
	return timer
}

func TestATickerStartedAtStartHandsItsSecondTickItsGridMomentWhenItFiresAsNextMakesIt(t *testing.T) {
	fake := &firesAfterCreate{Fake: clocktest.New(gridStart)}
	ticks := clock.NewTicker(fake, time.Minute, true)
	defer ticks.Stop()
	requireFired(t, "the first tick", sent(t, ticks, "the first tick"), gridStart)
	ticks.Took()
	fake.move = time.Minute + time.Second
	ticks.Next()
	if !fake.Now().Equal(at(1, 51)) {
		t.Fatalf("the fake stands at %s after Next, want 12:01:51: the move after the timer's making did not happen", fake.Now().Format(time.TimeOnly))
	}
	requireFired(t, "the second tick, fired as Next made its timer", sent(t, ticks, "the second tick"), at(1, 50))
}

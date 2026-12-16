package wakepace

import (
	"slices"
	"sync"
	"testing"
	"time"
)

const (
	// rate is eight wakes a minute, the rate these tests chose.
	rate = 8
	// interval is what one wake costs at that rate.
	interval = time.Minute / rate
)

// origin is the one instant the tests reserve from, so that every release reads as an offset from
// it and no test needs a clock.
var origin = time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

// reserveAll makes n reserves, every one of them at now, and returns their releases in the order
// they were made.
func reserveAll(l *Limiter, now time.Time, n int) []time.Time {
	releases := make([]time.Time, n)
	for i := range releases {
		releases[i] = l.Reserve(now)
	}
	return releases
}

// mostInAnyMinute is the largest number of the releases that fall within one minute of each other,
// counting both ends of the window. The releases must be sorted.
func mostInAnyMinute(releases []time.Time) int {
	most := 0
	for i, start := range releases {
		count := 0
		for _, release := range releases[i:] {
			if release.Sub(start) > time.Minute {
				break
			}
			count++
		}
		most = max(most, count)
	}
	return most
}

// The first wake a limiter is ever asked about runs at once: a daemon that has woken nobody has
// spent none of its rate.
func TestFirstReserveReturnsNow(t *testing.T) {
	if release := New(rate, 1).Reserve(origin); !release.Equal(origin) {
		t.Fatalf("the first Reserve(%s) = %s, want %s", origin, release, origin)
	}
}

// A queue saturated at one instant leaves at once and then exactly 60/rate seconds at a time, and
// no minute of it holds more than rate+burst wakes: the rate a deployment sets is the spacing,
// with nothing drawn on top of it.
func TestSaturatedQueueLeavesOneIntervalApart(t *testing.T) {
	for _, perMinute := range []int{1, 8, 12, 60} {
		spacing := 60 * time.Second / time.Duration(perMinute)
		releases := reserveAll(New(perMinute, 1), origin, 40)
		for i, release := range releases {
			want := origin.Add(time.Duration(i) * spacing)
			if !release.Equal(want) {
				t.Fatalf("at %d a minute, release %d = %s, want %s", perMinute, i, release, want)
			}
		}
		if most := mostInAnyMinute(releases); most > perMinute+1 {
			t.Errorf("at %d a minute, a minute of the run held %d releases, want no more than %d", perMinute, most, perMinute+1)
		}
	}
}

// A lone wake after an idle minute runs at once: the bucket refilled while nothing woke.
func TestAWakeAfterAnIdleMinuteRunsAtOnce(t *testing.T) {
	l := New(rate, 1)
	releases := reserveAll(l, origin, rate)
	idle := releases[len(releases)-1].Add(time.Minute)
	if release := l.Reserve(idle); !release.Equal(idle) {
		t.Fatalf("Reserve(%s) a minute after the run = %s, want %s", idle, release, idle)
	}
}

// A rate of zero is the pacing off: every wake runs the moment its caller asks.
func TestRateZeroPacesNothing(t *testing.T) {
	for i, release := range reserveAll(New(0, 1), origin, 40) {
		if !release.Equal(origin) {
			t.Fatalf("release %d with the pacing off = %s, want %s", i, release, origin)
		}
	}
}

// A burst of two lets two wakes go at once; from the third on the spacing promise holds, one
// interval between one paced wake and the next.
func TestBurstLetsItsFirstWakesGoAtOnce(t *testing.T) {
	const burst = 2
	for i, release := range reserveAll(New(rate, burst), origin, 40) {
		want := origin.Add(time.Duration(max(i-burst+1, 0)) * interval)
		if !release.Equal(want) {
			t.Fatalf("release %d of a burst of %d = %s, want %s", i, burst, release, want)
		}
	}
}

// Whatever clock a caller reserves from, the moment it is given carries no monotonic reading: the
// engine's now is wall-only (Clock().UTC()) and a machine's is time.Now(), which has one, and a
// limiter fed both would set its arrival time from one clock and compare it against the other.
// Reserve strips the reading from the now it is handed, so every lane's wait is read from the
// wall clock the moments were written on.
func TestReserveReturnsNoMonotonicReading(t *testing.T) {
	for _, rate := range []int{rate, 0} {
		l := New(rate, 1)
		for i := range 3 {
			release := l.Reserve(time.Now())
			if release != release.Round(0) {
				t.Fatalf("release %d at rate %d = %s, want it stripped of its monotonic reading", i, rate, release)
			}
		}
	}
}

// A burst below one is a burst of one, not a panic and not a pace that runs backwards: the
// configuration layer refuses such a burst by name, and the limiter still has to hold the rate if
// one reaches it.
func TestBurstBelowOneActsAsOne(t *testing.T) {
	for _, burst := range []int{0, -1} {
		for i, release := range reserveAll(New(rate, burst), origin, 40) {
			want := origin.Add(time.Duration(i) * interval)
			if !release.Equal(want) {
				t.Fatalf("release %d of a burst of %d = %s, want %s, the schedule of a burst of 1", i, burst, release, want)
			}
		}
	}
}

// Several goroutines reserving at once get a schedule as orderly as one goroutine's: every wake
// its own moment, and the rate kept across all of them.
func TestConcurrentReservesShareOneSchedule(t *testing.T) {
	const goroutines, each = 10, 10
	l := New(rate, 1)
	releases := make([]time.Time, goroutines*each)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				releases[g*each+i] = l.Reserve(origin)
			}
		}()
	}
	wg.Wait()

	slices.SortFunc(releases, time.Time.Compare)
	if distinct := slices.CompactFunc(slices.Clone(releases), time.Time.Equal); len(distinct) != len(releases) {
		t.Fatalf("%d reserves gave %d distinct releases, want %d", len(releases), len(distinct), len(releases))
	}
	if !releases[0].Equal(origin) {
		t.Errorf("the earliest release = %s, want %s", releases[0], origin)
	}
	for i, release := range releases[1:] {
		if gap := release.Sub(releases[i]); gap < interval {
			t.Fatalf("the gap before release %d was %s, want at least %s", i+1, gap, interval)
		}
	}
}

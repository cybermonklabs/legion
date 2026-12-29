package wakepace

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	rate     = 8
	interval = time.Minute / rate
)

var origin = time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

func reserveAll(l *Limiter, now time.Time, n int) []time.Time {
	releases := make([]time.Time, n)
	for i := range releases {
		releases[i] = l.Reserve(now)
	}
	return releases
}

func jitterCycle(parts ...time.Duration) func(time.Duration) time.Duration {
	next := 0
	return func(time.Duration) time.Duration {
		part := parts[next%len(parts)]
		next++
		return part
	}
}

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

func TestSaturatedQueueLeavesOneIntervalApart(t *testing.T) {
	releases := reserveAll(New(rate, 1, nil), origin, 40)
	for i, release := range releases {
		want := origin.Add(time.Duration(i) * interval)
		if !release.Equal(want) {
			t.Fatalf("release %d = %s, want %s", i, release, want)
		}
	}
	if most := mostInAnyMinute(releases); most > rate+1 {
		t.Errorf("a minute of the run held %d releases, want no more than %d", most, rate+1)
	}
}

func TestJitterKeepsEveryGapBetweenOneIntervalAndTwo(t *testing.T) {
	for name, jitter := range map[string]func(time.Duration) time.Duration{
		"half an interval every time": jitterCycle(interval / 2),
		"a part that varies":          jitterCycle(0, interval/4, interval/2, 3*interval/4, interval-time.Nanosecond),
	} {
		releases := reserveAll(New(rate, 1, jitter), origin, 40)
		gaps := make([]time.Duration, 0, len(releases)-1)
		for i, release := range releases[1:] {
			gap := release.Sub(releases[i])
			if gap < interval || gap > 2*interval {
				t.Fatalf("%s: the gap before release %d was %s, want between %s and %s", name, i+1, gap, interval, 2*interval)
			}
			gaps = append(gaps, gap)
		}
		allEqual := len(slices.Compact(slices.Clone(gaps))) == 1
		if varies := name == "a part that varies"; allEqual == varies {
			t.Errorf("%s: the gaps were all %s? %t, want %t", name, gaps[0], allEqual, !varies)
		}
	}
}

func TestNoMinuteHoldsMoreThanRatePlusBurst(t *testing.T) {
	jitter := jitterCycle(0, interval/3, interval-time.Nanosecond, interval/8, 2*interval/3)
	releases := reserveAll(New(rate, 1, jitter), origin, 40)
	if most := mostInAnyMinute(releases); most > rate+1 {
		t.Errorf("a minute of the run held %d releases, want no more than %d", most, rate+1)
	}
}

func TestReleasesComeOutInTheOrderReserved(t *testing.T) {
	jitter := jitterCycle(interval-time.Nanosecond, 0, interval/2, interval/5)
	releases := reserveAll(New(rate, 1, jitter), origin, 40)
	if !slices.IsSortedFunc(releases, time.Time.Compare) {
		t.Errorf("the releases came out %v, want them non-decreasing in the order reserved", releases)
	}
}

func TestAWakeAfterAnIdleMinuteRunsAtOnce(t *testing.T) {
	l := New(rate, 1, nil)
	releases := reserveAll(l, origin, rate)
	idle := releases[len(releases)-1].Add(time.Minute)
	if release := l.Reserve(idle); !release.Equal(idle) {
		t.Fatalf("Reserve(%s) a minute after the run = %s, want %s", idle, release, idle)
	}
}

func TestRateZeroPacesNothing(t *testing.T) {
	for i, release := range reserveAll(New(0, 1, nil), origin, 40) {
		if !release.Equal(origin) {
			t.Fatalf("release %d with the pacing off = %s, want %s", i, release, origin)
		}
	}
}

func TestBurstLetsItsFirstWakesGoAtOnce(t *testing.T) {
	const burst = 2
	for i, release := range reserveAll(New(rate, burst, nil), origin, 40) {
		want := origin.Add(time.Duration(max(i-burst+1, 0)) * interval)
		if !release.Equal(want) {
			t.Fatalf("release %d of a burst of %d = %s, want %s", i, burst, release, want)
		}
	}
}

func TestJitterAtABurstOfTwoKeepsEveryGapBetweenOneIntervalAndTwo(t *testing.T) {
	const burst = 2
	parts := []time.Duration{0, interval / 4, interval / 2, 3 * interval / 4, interval - time.Nanosecond}
	releases := reserveAll(New(rate, burst, jitterCycle(parts...)), origin, 40)

	want, drawn := origin, 0
	for i, release := range releases {
		if i >= burst {
			want, drawn = want.Add(interval+parts[drawn%len(parts)]), drawn+1
		}
		if !release.Equal(want) {
			t.Fatalf("release %d of a jittered burst of %d = %s, want %s", i, burst, release, want)
		}
	}
	for i, release := range releases[burst:] {
		gap := release.Sub(releases[burst-1+i])
		if gap < interval || gap >= 2*interval {
			t.Fatalf("the gap before release %d of a jittered burst of %d was %s, want at least %s and less than %s",
				burst+i, burst, gap, interval, 2*interval)
		}
	}
	if most := mostInAnyMinute(releases); most > rate+burst {
		t.Errorf("a minute of the run held %d releases, want no more than %d", most, rate+burst)
	}
}

func TestReserveReturnsNoMonotonicReading(t *testing.T) {
	for _, rate := range []int{rate, 0} {
		l := New(rate, 1, nil)
		for i := range 3 {
			release := l.Reserve(time.Now())
			if release != release.Round(0) {
				t.Fatalf("release %d at rate %d = %s, want it stripped of its monotonic reading", i, rate, release)
			}
		}
	}
}

func TestBurstBelowOneActsAsOne(t *testing.T) {
	for _, burst := range []int{0, -1} {
		for i, release := range reserveAll(New(rate, burst, nil), origin, 40) {
			want := origin.Add(time.Duration(i) * interval)
			if !release.Equal(want) {
				t.Fatalf("release %d of a burst of %d = %s, want %s, the schedule of a burst of 1", i, burst, release, want)
			}
		}
	}
}

func TestConcurrentReservesShareOneSchedule(t *testing.T) {
	const goroutines, each = 10, 10
	l := New(rate, 1, nil)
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
	testwait.Returns(t, "the 10 reserving goroutines to end", wg.Wait)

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

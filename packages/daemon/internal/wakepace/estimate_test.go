package wakepace

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// seededJitter is the daemon's own jitter — a draw from [0, interval) — from a source seeded with
// a fixed value, so a run of this file draws the same numbers every time. The daemon passes
// math/rand/v2's global rand.N (wakepace.New).
func seededJitter() func(time.Duration) time.Duration {
	source := rand.New(rand.NewPCG(0x8048, 0x5682))
	return func(i time.Duration) time.Duration { return time.Duration(source.Int64N(int64(i))) }
}

// ranAfterItsEstimate joins turnsAhead filler places and then one more, reads that last place's
// estimate as it joins, runs the clock until every place is let out, and answers how far the last
// place's let-out fell after the estimate its join was given, in intervals. No place passes
// another and none leaves, so the two things that move a waiting place's estimate are out of the
// measure and what is left is the pace and its jitter (dispatch://INFRA-8048 R1).
//
// Each sample runs on the caller's pacer and clock: the limiter goes on counting the jitter it
// draws, as a daemon's does, and the clock drops the timers it has fired (paceClock.move), so the
// measure's tens of thousands of turns cost no more than the places still waiting.
func ranAfterItsEstimate(t *testing.T, p *Pacer, clock *paceClock, turnsAhead int) float64 {
	t.Helper()
	for range turnsAhead {
		p.Join(Second)
	}
	pl := p.Join(Second)
	estimate := pl.Estimate()
	var let Let
	for out := false; !out; let, out = pl.Let() {
		clock.advance(time.Duration(turnsAhead+4) * 2 * interval)
	}
	if let.At.IsZero() {
		t.Fatalf("a place %d turns back was not let out", turnsAhead)
	}
	return float64(let.At.Sub(estimate)) / float64(interval)
}

func median(xs []float64) float64 {
	sorted := slices.Clone(xs)
	slices.Sort(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// TestEstimateCountsTheLimiterMeanSpacing is check c-estimate of
// dispatch://INFRA-8048/artifact/verification-md, for R1: the due time a waiting launch reads
// counts each turn ahead of it at the limiter's mean spacing — the interval plus the mean of the
// jitter the limiter draws — and not at the interval alone.
//
// The measure is the median of the signed difference between the moment a wake ran and the due
// time its join was given, in intervals, over 1,000 wakes at a number of turns ahead drawn from 1
// to 200, and then over 300 wakes at each of 10, 50 and 200 turns ahead. The spread of a single
// wake around its estimate is the jitter and is not bounded: at 200 turns its standard deviation
// is about 4 intervals, so a test that asserted on one wake would be a flake.
//
// The negative control is the code at 10b9e593, which counted one Interval per turn: at 50 turns
// ahead the median is then about 25 intervals late and every group below fails.
func TestEstimateCountsTheLimiterMeanSpacing(t *testing.T) {
	draw := rand.New(rand.NewPCG(0x1464, 0x7985))
	clock := newPaceClock()
	p := NewPacer(New(rate, 1, seededJitter()), clock.Now, clock.At)

	mixed := make([]float64, 0, 1000)
	for range 1000 {
		mixed = append(mixed, ranAfterItsEstimate(t, p, clock, 1+int(draw.Int64N(200))))
	}
	if m := median(mixed); m < -1 || m > 1 {
		t.Errorf("over 1,000 wakes at 1 to 200 turns ahead, the median run less the due time read at the join is %.2f intervals, want it within 1", m)
	}

	for _, ahead := range []int{10, 50, 200} {
		group := make([]float64, 0, 300)
		for range 300 {
			group = append(group, ranAfterItsEstimate(t, p, clock, ahead))
		}
		if m := median(group); m < -1 || m > 1 {
			t.Errorf("over 300 wakes at %d turns ahead, the median run less the due time read at the join is %.2f intervals, want it within 1", ahead, m)
		}
	}
}

// TestPaceIsTheLimitersOwnSpacing pins what Estimate multiplies by: the limiter reports the
// spacing it keeps, measured from the jitter it has drawn, rather than the caller's assumption
// about the draw. A limiter that has drawn nothing yet, and one built with no jitter at all,
// report their interval.
func TestPaceIsTheLimitersOwnSpacing(t *testing.T) {
	plain := New(rate, 1, nil)
	if got := plain.Pace(); got != interval {
		t.Errorf("Pace of a limiter with no jitter = %s, want its interval %s", got, interval)
	}

	jittered := New(rate, 1, func(i time.Duration) time.Duration { return i / 2 })
	if got := jittered.Pace(); got != interval {
		t.Errorf("Pace before any draw = %s, want the interval %s: nothing has been measured yet", got, interval)
	}
	now := origin
	for range 10 {
		now = jittered.Reserve(now)
	}
	if want := interval * 3 / 2; jittered.Pace() != want {
		t.Errorf("Pace after ten paced releases = %s, want %s", jittered.Pace(), want)
	}
}

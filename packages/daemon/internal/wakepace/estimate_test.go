package wakepace

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func seededJitter() func(time.Duration) time.Duration {
	source := rand.New(rand.NewPCG(0x8048, 0x5682))
	return func(i time.Duration) time.Duration { return time.Duration(source.Int64N(int64(i))) }
}

func ranAfterItsEstimate(t *testing.T, p *Pacer, clock *paceClock, turnsAhead int) float64 {
	t.Helper()
	if _, out := p.Join(Second).Let(); !out {
		t.Fatalf("the first place joined after the last sample's let-outs waits, want it let out at once: the bucket has refilled")
	}
	for range turnsAhead {
		p.Join(Second)
	}
	pl := p.Join(Second)
	if joined := pl.Joined(); !joined.Waited || joined.Ahead != turnsAhead {
		t.Fatalf("the place sampled behind %d filler joins waits %d turns back (waiting %t), want %d", turnsAhead, joined.Ahead, joined.Waited, turnsAhead)
	}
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

func TestAColdWaveIsEstimatedAsItRuns(t *testing.T) {
	const wave = 200
	clock := newPaceClock()
	p := NewPacer(New(rate, 1, seededJitter()), clock.Now, clock.At)
	places := make([]*Place, 0, wave)
	estimates := make([]time.Time, 0, wave)
	for range wave {
		pl := p.Join(Second)
		places = append(places, pl)
		estimates = append(estimates, pl.Estimate())
	}
	last := places[wave-1]
	for _, out := last.Let(); !out; _, out = last.Let() {
		clock.advance(time.Duration(wave) * 2 * interval)
	}
	errs := make([]float64, 0, wave)
	for i, pl := range places {
		let, out := pl.Let()
		if !out {
			t.Fatalf("launch %d of the wave was not let out", i)
		}
		errs = append(errs, float64(let.At.Sub(estimates[i]))/float64(interval))
	}
	if m := median(errs); m < -1 || m > 1 {
		t.Errorf("over a cold wave of %d launches, the median run less the due time read at the join is %.2f intervals, want it within 1", wave, m)
	}
}

func TestPaceIsTheIntervalAndTheJittersMean(t *testing.T) {
	plain := New(rate, 1, nil)
	if got := plain.Pace(); got != interval {
		t.Errorf("Pace of a limiter with no jitter = %s, want its interval %s", got, interval)
	}

	want := interval * 3 / 2
	jittered := New(rate, 1, func(i time.Duration) time.Duration { return i / 10 })
	if got := jittered.Pace(); got != want {
		t.Errorf("Pace of a jittered limiter before any draw = %s, want %s, the interval and the mean of a draw from [0, interval)", got, want)
	}
	now := origin
	for range 10 {
		now = jittered.Reserve(now)
	}
	if got := jittered.Pace(); got != want {
		t.Errorf("Pace after ten paced releases = %s, want %s: the pace is the jitter's contract, not the draws made so far", got, want)
	}
}

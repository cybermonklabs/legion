package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Each shared listener's sweep passed once as it started and every interval after, so two listeners
// started together - a rollout of both, a restart of both - passed together from then on, and their
// takeover passes reached the stream's leader as one burst. A sweep passes now at a phase of its own
// in each interval of the clock, read from the listener's pod name (sweepPhaseSeed) and never from
// when it started: two listeners started at the same instant pass apart, by their phases' distance.
//
// The control is two sweeps of one name, started at the same instant: they pass together, so the
// reading tells passes in phase from passes apart.
func TestTwoListenersStartedTogetherSweepOutOfPhase(t *testing.T) {
	t.Parallel()
	const interval = 4 * time.Second
	pods := [2]string{"listener-6c9d8f7b5-q2x7k", "listener-6c9d8f7b5-w7r3t"}
	phases := [2]time.Duration{}
	for i, pod := range pods {
		phases[i] = sweepPhase(pod+" kept role sweep", interval)
	}
	apart := circularDistance(phases[0], phases[1], interval)
	if apart < interval/4 {
		t.Fatalf("the two pods' phases are %s and %s, %s apart in %s: the row needs two names whose phases lie at least a quarter of the interval apart", phases[0], phases[1], apart, interval)
	}
	// passTimes starts two sweeps at one instant of a fake clock (startSweep's clk) and returns the
	// moment of each one's first pass. The fake stands at a moment on no whole interval, so where
	// the passes fall is read from the phases and not from the start, and moves only to the
	// deadline of a wait a sweep armed, after the pass before it was taken, so each pass reads the
	// moment its own wait was due.
	passTimes := func(phases [2]time.Duration) [2]time.Time {
		t.Helper()
		start := time.Date(2026, 11, 28, 9, 30, 1, 250_000_000, time.UTC)
		fake := clocktest.New(start)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var mu sync.Mutex
		var first [2]time.Time
		passed := make(chan struct{}, 2)
		var loops []<-chan struct{}
		for i, phase := range phases {
			loops = append(loops, startSweep(ctx, fake, interval, phase, func(context.Context) {
				mu.Lock()
				defer mu.Unlock()
				if first[i].IsZero() {
					first[i] = fake.Now()
					passed <- struct{}{}
				}
			}))
		}
		// The two first waits, earliest first; two waits due together are fired by one move. Each
		// falls inside the sweep's first interval.
		for _, at := range fake.AwaitArmed(t, "each sweep to arm the wait for its first pass", 2) {
			if wait := at.Sub(start); wait <= 0 || wait > interval {
				t.Fatalf("a sweep armed its first pass %s after its start, want within its first interval of %s", wait, interval)
			}
			if fake.Now().Before(at) {
				fake.Set(at)
			}
			testwait.Receive(t, "a sweep's first pass at "+at.Format(time.RFC3339Nano), passed)
		}
		cancel()
		for _, done := range loops {
			testwait.Receive(t, "a sweep to return once its context ended", done)
		}
		mu.Lock()
		defer mu.Unlock()
		return first
	}
	gap := func(times [2]time.Time) time.Duration {
		return circularDistance(times[0].Sub(times[1]), 0, interval)
	}

	if got := gap(passTimes(phases)); got != apart {
		t.Fatalf("two sweeps started together passed %s apart, want %s, the distance of their phases", got, apart)
	}
	if got := gap(passTimes([2]time.Duration{phases[0], phases[0]})); got != 0 {
		t.Fatalf("control: two sweeps of one phase started together passed %s apart, want together", got)
	}
}

// A sweep's passes fall where the clock, less the phase, is a whole number of intervals, read from
// the epoch and never from the listener's start: a listener that restarted passes where it passed
// before, and its first pass comes within one interval of its start. Each row is a clock reading
// and the wait to the next pass; a sweep that counted from its start would wait a whole interval at
// every reading.
func TestASweepsPassesFallAtItsPhaseOfTheClock(t *testing.T) {
	t.Parallel()
	const interval, phase = 5 * time.Minute, 90 * time.Second
	boundary := time.Unix(1_800_000_000-1_800_000_000%300, 0)
	for _, row := range []struct {
		name string
		now  time.Time
		want time.Duration
	}{
		{"at an interval's start", boundary, phase},
		{"just before the phase", boundary.Add(phase - time.Second), time.Second},
		{"at the phase itself, the next interval's", boundary.Add(phase), interval},
		{"just past the phase", boundary.Add(phase + time.Second), interval - time.Second},
		{"at the interval's end", boundary.Add(interval - time.Nanosecond), phase + time.Nanosecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := untilPhase(row.now, interval, phase); got != row.want {
				t.Errorf("untilPhase(%s, %s, %s) = %s, want %s", row.now.UTC().Format(time.RFC3339Nano), interval, phase, got, row.want)
			}
		})
	}
}

// circularDistance is how far apart a and b lie on a circle of length interval.
func circularDistance(a, b, interval time.Duration) time.Duration {
	d := (a - b) % interval
	if d < 0 {
		d += interval
	}
	return min(d, interval-d)
}

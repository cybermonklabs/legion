package wakepace

import (
	"testing"
	"time"
)

// halfInterval is a jitter that draws exactly half an interval every time, which the daemon's own
// draw from [0, interval) averages: a test that drew at random could only assert a band, and the
// fault this file pins — an estimate that counted the interval and not the jitter — sits inside
// any band wide enough to hold a random draw.
func halfInterval(i time.Duration) time.Duration { return i / 2 }

// jitteredPacer is newPacer with halfInterval for its jitter, so every paced turn falls one and a
// half intervals after the one before it.
func jitteredPacer(perMinute, burst int) (*Pacer, *paceClock) {
	clock := newPaceClock()
	return NewPacer(New(perMinute, burst, halfInterval), clock.Now, clock.At), clock
}

// letOutOf joins waiting places behind one that is let out at the Join, reads the estimate of the
// last one, runs the clock until every place is let out, and answers the estimate the last place
// was given and the moment it really came out.
func letOutOf(t *testing.T, p *Pacer, clock *paceClock, waiting int) (estimated, at time.Time) {
	t.Helper()
	p.Join(Second) // The bucket is full, so this one is let out at its Join and reserves the first turn.
	var last *Place
	for range waiting {
		last = p.Join(Second)
	}
	estimated = last.Estimate()
	clock.advance(time.Hour)
	let, out := last.Let()
	if !out {
		t.Fatalf("the last of %d waiting places was not let out within an hour", waiting)
	}
	return estimated, let.At
}

// TestEstimateCountsTheJitterTheLimiterDraws is the fault of dispatch://INFRA-8048: a waiting
// wake's due time is the pacer's estimate, read afresh at every read, and the estimate counted one
// interval for each turn ahead of the wake while the limiter spaced its turns by an interval plus
// the jitter it drew. Every due time of a wave was so about a third early, and an operator who
// read one twice saw it move later with nothing in the daemon having changed.
//
// The control is the same pacer with no jitter: there the two agree whatever Estimate counts, so
// a run where the control alone passes says the estimate is reading the limiter's pace rather
// than assuming it.
func TestEstimateCountsTheJitterTheLimiterDraws(t *testing.T) {
	t.Run("control: no jitter, so a turn costs an interval", func(t *testing.T) {
		p, clock := newPacer(rate, 1)
		estimated, at := letOutOf(t, p, clock, 20)
		if !estimated.Equal(at) {
			t.Errorf("the 20th waiting place was estimated at +%s and let out at +%s",
				estimated.Sub(origin), at.Sub(origin))
		}
		if want := turnAt(20); !at.Equal(want) {
			t.Errorf("the 20th waiting place came out at +%s, want +%s: without jitter every turn falls on an interval",
				at.Sub(origin), want.Sub(origin))
		}
	})

	t.Run("a turn costs the interval and the jitter drawn with it", func(t *testing.T) {
		p, clock := jitteredPacer(rate, 1)
		estimated, at := letOutOf(t, p, clock, 20)
		if !estimated.Equal(at) {
			t.Errorf("the 20th waiting place was estimated at +%s and let out at +%s; the estimate is %s out over 20 turns",
				estimated.Sub(origin), at.Sub(origin), at.Sub(estimated))
		}
		if want := origin.Add(20 * 3 * interval / 2); !at.Equal(want) {
			t.Errorf("the 20th waiting place came out at +%s, want +%s: each turn costs an interval and half of one",
				at.Sub(origin), want.Sub(origin))
		}
	})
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

	jittered := New(rate, 1, halfInterval)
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

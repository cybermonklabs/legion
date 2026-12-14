// Package wakepace bounds the wakes a Legion daemon causes a minute — the role processes it
// launches — where a deployment sets a rate (`worker_wakes_per_minute`); with no rate set the
// daemon builds no pacer, and every wake leaves when it is due. A caller takes a place for every
// wake it is about to cause (Pacer.Join) and holds that wake until the pacer lets the place out.
//
// Neither the limiter nor the pacer holds a clock. The limiter is handed a now with each
// reservation, and the pacer is built over its caller's now and its caller's timer, which is what
// lets the daemon pace on the clock its machines already keep, and what lets a test decide the
// whole behaviour with no wall clock at all. golang.org/x/time/rate takes a caller's instant too
// (ReserveN, AllowN), but its float token arithmetic would not reproduce the exact instants this
// package's tests assert, which is why the daemon paces its wakes here instead.
//
// A Pacer puts two queues in front of one Limiter, so that a wake that must not wait behind a
// restart's backlog — one for a role with an Envoy message waiting, which Envoy keeps for a role
// only an hour, or the relaunch of a role whose own process died — goes ahead of the rest. The one
// token bucket keeps the rate: the queues decide only which wake takes each turn it gives, never
// how many turns a minute there are. A share of one turn in four keeps the other queue moving, so a
// wave of message wakes slows the rest rather than starving it. A waiting wake holds a place in its
// queue, not a moment: a moment handed out would live on in its holder's timer or row, and moving
// a wake ahead of it would cost a write for every wake it passed.
package wakepace

import (
	"sync"
	"time"
)

// Limiter is one wake queue's pace: at most rate wakes a minute, let out in bursts of at most
// burst, every paced release exactly one interval after the one before it. It is a token bucket in
// its GCRA form — one theoretical arrival time rather than a counter and a refill timer — and is
// safe for use from several goroutines.
type Limiter struct {
	// interval is what one wake costs, time.Minute / rate. Zero is the pacing off.
	interval time.Duration
	// burst is how many wakes may leave at once before the pacing bites, never below 1.
	burst int

	mu sync.Mutex
	// tat is the theoretical arrival time: the moment the bucket is empty again, counting every
	// wake reserved so far.
	tat time.Time
}

// New builds a limiter of rate wakes a minute in bursts of burst.
//
// A rate of zero or less turns the pacing off: every Reserve then returns its own now. A burst
// below 1 is treated as 1. The configuration layer refuses a smaller one by name, and a burst of
// zero would hold each release a further interval out and so hand the operator half the rate it
// asked for.
func New(rate, burst int) *Limiter {
	l := &Limiter{burst: max(burst, 1)}
	if rate > 0 {
		l.interval = time.Minute / time.Duration(rate)
	}
	return l
}

// Interval is what one wake costs at this limiter's rate, time.Minute / rate: the spacing between
// two paced releases. Zero is the pacing off.
func (l *Limiter) Interval() time.Duration { return l.interval }

// Reserve returns the moment this wake may run, given the caller's own now: now itself while the
// rate is unspent — a fresh limiter, a burst still open, or a queue that has been idle long enough
// for the bucket to refill — and otherwise one interval after the release before it. It never
// returns a moment before now.
//
// The wake is charged on the reserve, not on the release, so a caller that reserves a wake and
// then drops it has still spent a wake's worth of the rate.
//
// now is stripped of its monotonic reading (Round(0)) before anything reads it, so that the
// limiter is fed one kind of clock whoever reserves and a theoretical arrival time set from one
// reading is never compared against another kind. A moment this limiter returns is so a
// wall-clock moment, the kind a caller hands to a timer or writes into a row, and a wall-clock
// step moves every wait together.
func (l *Limiter) Reserve(now time.Time) time.Time {
	now = now.Round(0)
	if l.interval == 0 {
		return now
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	// The bucket is full as far back as burst-1 intervals before the theoretical arrival time, so
	// a queue idle for that long — a fresh limiter among them, whose tat is the zero time — wakes
	// at once.
	release := now
	if base := l.tat.Add(-time.Duration(l.burst-1) * l.interval); base.After(now) {
		release = base
	}
	if l.tat.Before(now) {
		l.tat = now
	}
	l.tat = l.tat.Add(l.interval)
	return release
}

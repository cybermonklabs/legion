package wakepace

import (
	"sync"
	"time"
)

type Limiter struct {
	interval time.Duration
	burst    int
	jitter   func(interval time.Duration) time.Duration

	mu  sync.Mutex
	tat time.Time
}

func New(rate, burst int, jitter func(interval time.Duration) time.Duration) *Limiter {
	l := &Limiter{burst: max(burst, 1), jitter: jitter}
	if rate > 0 {
		l.interval = time.Minute / time.Duration(rate)
	}
	return l
}

func (l *Limiter) Interval() time.Duration { return l.interval }

func (l *Limiter) Pace() time.Duration {
	if l.jitter == nil {
		return l.interval
	}
	return l.interval + l.interval/2
}

func (l *Limiter) Reserve(now time.Time) time.Time {
	now = now.Round(0)
	if l.interval == 0 {
		return now
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	release, arrival := now, now
	if base := l.tat.Add(-time.Duration(l.burst-1) * l.interval); base.After(now) {
		release = base
		if l.jitter != nil {
			release = release.Add(l.jitter(l.interval))
		}
		if release.Before(now) {
			release = now
		}
		arrival = release.Add(time.Duration(l.burst-1) * l.interval)
	}
	if l.tat.Before(arrival) {
		l.tat = arrival
	}
	l.tat = l.tat.Add(l.interval)
	return release
}

func (l *Limiter) spendWithoutBurst(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tat = now.Add(time.Duration(l.burst) * l.interval)
}

func (l *Limiter) resumeAfterHold(since, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tat.After(since) {
		l.tat = l.tat.Add(now.Sub(since))
	}
}

package main

import (
	"context"
	"sync"
	"time"
)

type receiveCopyFailure struct {
	mu     sync.Mutex
	since  time.Time
	reason string
	alarm  alarmThrottle
}

func (f *receiveCopyFailure) status(now time.Time) (time.Duration, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.since.IsZero() {
		return 0, ""
	}
	return max(now.Sub(f.since), 0), f.reason
}

func (f *receiveCopyFailure) clear() {
	f.mu.Lock()
	f.since, f.reason, f.alarm = time.Time{}, "", alarmThrottle{}
	f.mu.Unlock()
}

func (r *durableReceiver) followCopies(ctx context.Context) func() {
	if r.unreadCopies == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer r.copyFailure.clear()
		ticks := time.NewTicker(r.timing.durablePoll)
		defer ticks.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			err := r.unreadCopies()
			if err == nil || ctx.Err() != nil {
				return
			}
			now := time.Now()
			reason := err.Error()
			failure := &r.copyFailure
			failure.mu.Lock()
			if failure.since.IsZero() {
				failure.since = now
			}
			failure.reason = reason
			waited := now.Sub(failure.since)
			alarm := failure.alarm.due(r.timing, now, waited)
			failure.mu.Unlock()
			if alarm {
				r.alarm(reason, waited)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticks.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

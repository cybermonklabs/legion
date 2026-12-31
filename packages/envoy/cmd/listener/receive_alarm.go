package main

import (
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var errDurableStuck = errors.New("the lease holder could not prepare the durable within the alarm bound")

func (r *durableReceiver) abandon(err error, status leaseStatus) bool {
	if !errors.Is(err, errDurableStuck) {
		return r.refuse(err)
	}
	r.logger.Warn("giving the listener lease up: this pod cannot deliver from the durable", slog.String("consumer", r.consumer))
	r.lease.GiveUp(status.Term)
	return false
}

func (r *durableReceiver) refuse(err error) bool {
	if !errors.Is(err, errListenerDurableRefused) {
		return false
	}
	if r.refused != nil {
		r.refused(err)
	}
	return true
}

type alarmThrottle struct {
	alarmed time.Time
}

func (a *alarmThrottle) due(timing receiveConfig, now time.Time, waited time.Duration) bool {
	if waited < timing.alarmAfter || (!a.alarmed.IsZero() && now.Sub(a.alarmed) < timing.alarmEvery) {
		return false
	}
	a.alarmed = now
	return true
}

func (r *durableReceiver) alarm(reason string, waited time.Duration) {
	r.logger.Error(durableTakeoverAlarmLine,
		slog.String("consumer", r.consumer),
		slog.String("reason", reason),
		slog.Int64("waited_ms", waited.Milliseconds()),
	)
}

func grantRefused(err error) bool {
	return errors.Is(err, bus.ErrSubscriptionRefused) || errors.Is(err, bus.ErrPublishDenied)
}

func (r *durableReceiver) failed(attempt time.Time, err error) bool {
	now := time.Now()
	var held *durableClaimHeld
	refused := grantRefused(err) || errors.As(err, &held) && held.unheard
	r.mu.Lock()
	if r.failingSince.IsZero() {
		r.failingSince = attempt
	}
	r.failingReason, r.failingRefused = err.Error(), refused
	failing := now.Sub(r.failingSince)
	throttle, waited := &r.failAlarm, failing
	if take := r.taking; take != nil {
		throttle, waited = &take.alarm, now.Sub(take.start)
	}
	alarm := throttle.due(r.timing, now, waited)
	r.mu.Unlock()
	if alarm {
		r.alarm(err.Error(), waited)
	}
	return r.lease != nil && !refused && failing >= r.timing.alarmAfter
}

func (r *durableReceiver) succeeded() {
	r.mu.Lock()
	r.failingSince, r.failingReason, r.failingRefused, r.failAlarm = time.Time{}, "", false, alarmThrottle{}
	r.mu.Unlock()
}

package main

import (
	"context"
	"sync"
	"time"
)

type relaySocketObservation struct {
	point  observationPoint
	record func(observationEvent)
	mu     sync.Mutex
	result observedSocketCheck
}

func (o *relaySocketObservation) ended(at time.Time, code int, reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.result.At, o.result.Code, o.result.Reason = at, code, reason
}

func (o *relaySocketObservation) checked(ctx context.Context, reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.result.Outcome = "completed"
	if ctx.Err() != nil {
		o.result.Outcome = "context-ended"
	} else if reason == relaySocketReasonBrokerUnavailable {
		o.result.Outcome = "broker-unavailable"
	}
}

func (o *relaySocketObservation) emit(kind string, ordinal uint64, at, nextWatch, nextExpiry time.Time) {
	o.mu.Lock()
	if kind == observationSocketCheckArmed {
		o.result.Outcome = ""
	}
	result := o.result
	o.mu.Unlock()
	result.Ordinal = ordinal
	if result.At.IsZero() {
		result.At = at
	}
	result.NextWatch, result.NextExpiry = nextWatch, nextExpiry
	if kind == observationSocketCheckArmed {
		result.At, result.Outcome, result.Code, result.Reason = at, "", 0, ""
	}
	o.record(observationEvent{Kind: kind, observationPoint: o.point, Socket: &result})
}

package main

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func finishCounterRewrites(t *testing.T, r *termWeightRig) {
	t.Helper()
	r.deps.consumers.rewrites.stopping()
	r.deps.consumers.rewrites.await(testwait.Context(t))
}

func counterFilterCause(t *testing.T, r *termWeightRig, site string, w *counterWindow) {
	t.Helper()
	const id = "ses_counter"
	m := r.deps.consumers
	ctx := testwait.Context(t)
	switch site {
	case "filter step finds no consumer":
		name, _ := bus.SessionConsumerName(id)
		if err := r.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
			t.Fatal(err)
		}
	case "filter fence read fails":
		var armed atomic.Bool
		m.afterFilterUpdate = func() { armed.Store(true) }
		r.interestWrites.read = func(key string) error {
			if key == id && armed.CompareAndSwap(true, false) {
				return errors.New("the fence's read after the filter write failed")
			}
			return nil
		}
	case "filter fence out of passes", "filter corrective step fails":
		var reads atomic.Int64
		m.afterFilterUpdate = func() {
			if err := putStoredAgain(r.interests, id); err != nil {
				t.Errorf("move the interest row under the filter write: %v", err)
				return
			}
			w.outside[1]++
			if site == "filter corrective step fails" {
				r.interestWrites.read = func(key string) error {
					if key == id && reads.Add(1) == 2 {
						return errors.New("the corrective step's interest read failed")
					}
					return nil
				}
			}
		}
	case "filter update unanswered":
		m.consumers.SetInfoFault(func(string) error { return bus.ErrReconnecting })
	case "filter lock budget ends":
		fake := clocktest.New(r.start)
		m.clock = fake
		unlock := m.locks.lock(id)
		done := make(chan error, 1)
		go func() { done <- m.storedFilterWrite(ctx, r.harness.registry, id, filterAfterUnsubscribe) }()
		until := fake.Now().Add(sendRequestBound(sessionConsumerCallTimeout))
		fake.AwaitArmedAt(t, "the filter's wait for the session lock", until)
		fake.Set(until)
		if err := testwait.Receive(t, "the filter's lock wait to end", done); err == nil {
			t.Error("the held session lock did not refuse the filter write")
		}
		unlock()
		return
	}
	err := m.storedFilterWrite(ctx, r.harness.registry, id, filterAfterUnsubscribe)
	if site == "filter fence read fails" && !errors.Is(err, errFilterUnjudged) {
		t.Errorf("filter fence = %v, want an unjudged write", err)
	}
	if (site == "filter fence out of passes" || site == "filter corrective step fails") && !errors.Is(err, errFilterOlderRow) {
		t.Errorf("filter fence = %v, want an older-row end", err)
	}
	if site == "filter update unanswered" && !errors.Is(err, bus.ErrReconnecting) {
		t.Errorf("unanswered filter = %v, want reconnecting", err)
	}
}

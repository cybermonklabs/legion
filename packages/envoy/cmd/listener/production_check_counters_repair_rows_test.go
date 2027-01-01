//go:build testhooks

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func finishCounterRewrites(t *testing.T, r *termWeightRig) {
	t.Helper()
	r.deps.consumers.rewrites.stopping()
	r.deps.consumers.rewrites.await(testwait.Context(t))
}

func runRepairCounterRows(t *testing.T) {
	for _, site := range []string{
		"session reap", "clean stop", "consumer sweep",
		"session reap already created", "clean stop already created", "consumer sweep already created",
		"delete target read fails", "delete target finds no record",
		"delete Ensure refused", "delete Ensure unanswered",
		"delete rewrite compare-and-swap refused", "delete rewrite answer lost", "delete rewrite send fails then retries",
		"filter fence read fails", "filter fence out of passes", "filter corrective step fails",
		"filter lock budget ends", "filter update unanswered", "filter step finds no consumer",
		"registration repair writes nothing",
	} {
		t.Run(site, func(t *testing.T) {
			t.Parallel()
			runRepairCounterSite(t, site)
		})
	}
}

func runRepairCounterSite(t *testing.T, site string) {
	t.Helper()
	r := newCounterTermRig(t, false)
	const id = "ses_counter"
	ctx := testwait.Context(t)
	r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
	entry, err := r.sessions.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	m := r.deps.consumers
	m.rewrites.stopping()
	var w *counterWindow
	var targetReadTaken atomic.Bool
	prepare := func() {
		if _, err := r.sessions.Put(id, entry.Value()); err != nil {
			t.Errorf("write the registration the delete races: %v", err)
			return
		}
		w = startCounterWindowInHook(t, r)
		switch site {
		case "delete target read fails", "delete target finds no record":
			r.sessionWrites.readLeader = func(key string) error {
				if key == id && targetReadTaken.CompareAndSwap(false, true) {
					if site == "delete target finds no record" {
						return nats.ErrKeyNotFound
					}
					return errors.New("the repair target's entry read failed")
				}
				return nil
			}
		case "delete rewrite compare-and-swap refused":
			var once sync.Once
			r.sessionWrites.beforeUpdate = func(key string) {
				if key == id {
					once.Do(func() {
						if _, err := r.sessions.Put(id, entry.Value()); err != nil {
							t.Errorf("move the entry under the rewrite: %v", err)
							return
						}
						w.outside[0]++
					})
				}
			}
		case "delete rewrite answer lost":
			var once sync.Once
			r.sessionWrites.answer = func(write observedBucketWrite) (err error) {
				if write.key == id {
					once.Do(func() { err = nats.ErrTimeout })
				}
				return err
			}
		case "delete rewrite send fails then retries":
			var once sync.Once
			r.sessionWrites.beforeSend = func(kind, key string) (err error) {
				if kind == "Update" && key == id {
					once.Do(func() { err = errors.New("the first rewrite send did not reach the server") })
				}
				return err
			}
		}
	}
	if strings.HasPrefix(site, "filter ") || site == "registration repair writes nothing" {
		w = startCounterWindow(t, r)
	} else {
		m.beforeConsumerDelete = func(string) { prepare() }
		m.beforeDeleteRepair = func(string) {
			if strings.Contains(site, "already created") {
				want, finding, _ := m.registeredTarget(ctx, r.deps, id, repairFloor{}, repairAfterDelete)
				if finding != registeredTargetBuilt {
					t.Errorf("target before the competing create = %v", finding)
					return
				}
				if _, err := m.consumers.Ensure(ctx, id, want.filter, want.start); err != nil {
					t.Errorf("create the consumer before the repair: %v", err)
					return
				}
			}
			if site == "delete Ensure refused" || site == "delete Ensure unanswered" {
				m.consumers.SetCreateFault(func(string) error {
					if site == "delete Ensure refused" {
						return bus.ErrConsumerLimitReached
					}
					return nats.ErrTimeout
				})
			}
		}
		if strings.HasPrefix(site, "delete target ") {
			m.afterDeleteRepairFence = func(string) {
				if !targetReadTaken.Load() {
					t.Error("the repair did not meet the planted read of its target")
				}
			}
		}
	}
	switch {
	case site == "session reap":
		_, gone := r.harness.sessions.Windows()
		r.stamp.Advance(gone + time.Millisecond)
		if got := r.harness.sessions.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, sessionID string) { m.deleteConsumer(call, r.deps, sessionID, nil, nil) }}); got != 1 {
			t.Errorf("reaped %d sessions, want 1", got)
		}
	case site == "session reap already created":
		_, gone := r.harness.sessions.Windows()
		r.stamp.Advance(gone + time.Millisecond)
		r.harness.sessions.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, sessionID string) { m.deleteConsumer(call, r.deps, sessionID, nil, nil) }})
	case strings.HasPrefix(site, "clean stop"):
		r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
		m.awaitDeletes(ctx)
	case strings.HasPrefix(site, "consumer sweep"):
		if err := r.harness.sessions.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		relays := &sessionRelays{}
		relays.owned.Store(true)
		sweep := &sessionConsumerSweep{delivery: m, sessions: r.harness.sessions, deps: r.deps, relays: relays, logger: logging.NewWithWriter("test", io.Discard)}
		sweep.pass(ctx)
	case strings.HasPrefix(site, "delete "):
		if err := r.harness.sessions.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		if !m.deleteConsumer(ctx, r.deps, id, nil, nil) {
			t.Error("the delete did not reach its repair")
		}
	case site == "registration repair writes nothing":
		m.repairRegistered(ctx, r.deps, id, repairFloor{}, repairAfterRegistration)
	default:
		counterFilterCause(t, r, site, w)
	}
	if w == nil {
		t.Fatal("the consumer-deleting path did not reach the registration race before its repair")
	}
	finishCounterRewrites(t, r)
	wantSends := int64(1)
	if strings.Contains(site, "already created") || site == "registration repair writes nothing" {
		wantSends = 0
	}
	if site == "delete rewrite compare-and-swap refused" || site == "delete rewrite answer lost" || site == "delete rewrite send fails then retries" {
		wantSends = 2
	}
	if got := w.sent(0); got != wantSends {
		t.Errorf("%s sent %d repair rewrites, want %d", site, got, wantSends)
	}
	w.require(t, map[string]int64{"SessionConsumerRepairRewrites": w.sent(0)})
	stored, err := r.sessions.Get(id)
	if err != nil || !slices.Equal(stored.Value(), entry.Value()) {
		t.Errorf("repair changed the entry bytes or heartbeat: %v", err)
	}
	outcomes := w.outcomes(t)[0]
	if site == "delete rewrite compare-and-swap refused" && outcomes["refused"] != 1 {
		t.Errorf("rewrite outcomes = %v, want one refused compare-and-swap", outcomes)
	}
	if site == "delete rewrite answer lost" && outcomes["lost"] != 1 {
		t.Errorf("rewrite outcomes = %v, want one committed rewrite whose answer was lost", outcomes)
	}
	if site == "delete rewrite send fails then retries" && outcomes["failed"] != 1 {
		t.Errorf("rewrite outcomes = %v, want one failed send and its retry", outcomes)
	}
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
		go func() {
			done <- m.storedFilterWrite(ctx, r.harness.registry, r.deps.sessions, id, filterAfterUnsubscribe)
		}()
		until := fake.Now().Add(sendRequestBound(sessionConsumerCallTimeout))
		fake.AwaitArmedAt(t, "the filter's wait for the session lock", until)
		fake.Set(until)
		if err := testwait.Receive(t, "the filter's lock wait to end", done); err == nil {
			t.Error("the held session lock did not refuse the filter write")
		}
		unlock()
		return
	}
	err := m.storedFilterWrite(ctx, r.harness.registry, r.deps.sessions, id, filterAfterUnsubscribe)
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

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type routeBounds struct {
	*clocktest.Fake
	mu   sync.Mutex
	arms []routeBound
}

type routeBound struct {
	armed, due time.Time
}

func newRouteBounds(d *listenerDeps) *routeBounds {
	bounds := &routeBounds{Fake: clocktest.New(time.Now())}
	d.clock = bounds
	if d.consumers != nil {
		d.consumers.clock = clocktest.Held()
	}
	return bounds
}

func (c *routeBounds) record(due time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.arms = append(c.arms, routeBound{armed: c.Fake.Now(), due: due})
}

func (c *routeBounds) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.record(c.Fake.Now().Add(d))
	return c.Fake.WithTimeout(ctx, d)
}

func (c *routeBounds) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	c.record(c.Fake.Now().Add(d))
	return c.Fake.WithTimeoutCause(ctx, d, cause)
}

func (c *routeBounds) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	c.record(at)
	return c.Fake.WithDeadline(ctx, at)
}

func (c *routeBounds) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.arms)
}

func (c *routeBounds) since(from int) []routeBound {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]routeBound(nil), c.arms[from:]...)
}

func (c *routeBounds) endBy(t *testing.T, ctx context.Context, what string) {
	t.Helper()
	for ctx.Err() == nil {
		if _, moved := c.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], true
		}); !moved {
			t.Fatalf("%s still runs with no bound pending on the route's fake to end it", what)
		}
	}
}

func (c *routeBounds) requireRegistrationBounds(t *testing.T, what string, from int, started time.Time) {
	t.Helper()
	budget, record := listenerSendRequestBudget, knownRecordWriteBound()
	window := started.Add(budget).Add(record)
	for _, bound := range c.since(from) {
		span := bound.due.Sub(bound.armed)
		if span == budget && bound.armed.After(started) {
			t.Errorf("%s armed a bound of the route's whole budget, %s, at %s past its start: the route's budget was taken again",
				what, budget, bound.armed.Sub(started))
			continue
		}
		limit := started.Add(budget)
		if span == record || bound.due.Equal(window) || bound.due.Equal(window.Add(-knownRecordLeaderRead)) {
			limit = window
		}
		if bound.due.After(limit) {
			t.Errorf("%s armed a bound of %s at %s past its start, ending %s past it, beyond the registration's budget of %s and the record's own %s",
				what, span, bound.armed.Sub(started), bound.due.Sub(started), budget, record)
		}
	}
}

type knownLeaderReads struct {
	natsgo.KeyValue
	mu     sync.Mutex
	leader bus.KeyValue
	key    string
	reads  int
	at     func(ctx context.Context, n int) error
	after  func(n int, err error)
}

var errKnownLeaderUnopened = errors.New("the row's handle of the known-session bucket's leader is not open yet")

func (k *knownLeaderReads) wrap(kv bus.KeyValue) bus.KeyValue {
	k.KeyValue = kv.Legacy()
	return bus.NewKeyValue(k, kv.WatchHandle(), kv.Streams())
}

func (k *knownLeaderReads) open(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	leader, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket's leader handle: %v", err)
	}
	k.mu.Lock()
	k.leader = leader
	k.mu.Unlock()
	return conn
}

func (k *knownLeaderReads) arm(key string, at func(ctx context.Context, n int) error, after func(n int, err error)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.key, k.reads, k.at, k.after = key, 0, at, after
}

func (k *knownLeaderReads) disarm() { k.arm("", nil, nil) }

func (k *knownLeaderReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	k.mu.Lock()
	leader, at, after := k.leader, k.at, k.after
	n := 0
	if at != nil && key == k.key {
		k.reads++
		n = k.reads
	}
	k.mu.Unlock()
	if !leader.Opened() {
		return nil, errKnownLeaderUnopened
	}
	if n == 0 {
		return leader.NewestFromLeader(ctx, key)
	}
	var entry natsgo.KeyValueEntry
	err := at(ctx, n)
	if err == nil {
		entry, err = leader.NewestFromLeader(ctx, key)
	}
	if after != nil {
		after(n, err)
	}
	return entry, err
}

type admissionCase struct {
	*causeCase
	s       *causeSession
	role    string
	entries *bucketWriteProbe
	reads   *knownLeaderReads
	bounds  *routeBounds
	other   *causeRig
}

const admissionOther = "service:admission-other"

func (a *admissionCase) admitOther(t *testing.T) {
	if _, err := a.other.known.AdmitRegistration(testwait.Context(t), a.s.id, admissionOther, nil, nil); err != nil {
		t.Errorf("admit another principal's registration of %s: %v", a.s.id, err)
	}
}

type admissionRun struct {
	recorder        *httptest.ResponseRecorder
	from            int
	full, unchanged int64
	bounds          int
	started         time.Time
}

func (a *admissionCase) heartbeat(t *testing.T, what string, want causeWant, during func(call *routeCall)) admissionRun {
	t.Helper()
	run := admissionRun{bounds: a.bounds.mark(), started: a.bounds.Now()}
	fullBefore, unchangedBefore := a.a.registrations(t)
	_, run.from = registerOnWire(t, a.wire, a.a.sessionConsumerRig, a.a.met, a.s, what, want, func() *httptest.ResponseRecorder {
		call := sendAsync(a.a, http.MethodPost, "/v1/interests/subscribe", a.s.encoded(t, a.s.body))
		if during != nil {
			during(call)
		}
		testwait.Receive(t, what+" to be answered", call.done)
		run.recorder = call.recorder
		return call.recorder
	})
	fullAfter, unchangedAfter := a.a.registrations(t)
	run.full, run.unchanged = fullAfter-fullBefore, unchangedAfter-unchangedBefore
	return run
}

func (a *admissionCase) requireFullPathRequests(t *testing.T, what string, run admissionRun, renewals int) {
	t.Helper()
	requests, _ := heartbeatRequests(t, a.wire, run.from, a.s.consumer)
	t.Logf("%s sent %v", what, requests)
	if infos := requests[causeInfoSubject(a.s.consumer)]; infos < 2 {
		t.Errorf("%s sent %d CONSUMER.INFO of %s, want the full path's consumer call and its repair's read, at least 2", what, infos, a.s.consumer)
	}
	row := testnats.KVSubject(bus.InterestBucket, a.s.id)
	if reads := requests["direct get "+row] + requests["leader read "+row]; reads == 0 {
		t.Errorf("%s read no interest row of %s, want the full path's read of it", what, a.s.id)
	}
	claim := testnats.KVSubject(bus.RoleClaimBucket, store.RoleClaimKeyOf(a.role))
	if read, written := requests["direct get "+claim], requests["write "+claim]; read != renewals || written != renewals {
		t.Errorf("%s read the claim of %s %d times and wrote it %d times, want %d of each: the renewal of each path it ran", what, a.role, read, written, renewals)
	}
}

func requireRefused(t *testing.T, what string, run admissionRun) {
	t.Helper()
	if run.recorder.Code != http.StatusServiceUnavailable || run.recorder.Header().Get("Retry-After") != "1" {
		t.Errorf("%s was answered %d with Retry-After %q (%s), want 503 with Retry-After: 1", what, run.recorder.Code, run.recorder.Header().Get("Retry-After"), strings.TrimSpace(run.recorder.Body.String()))
	}
}

func requireBothPaths(t *testing.T, what string, run admissionRun) {
	t.Helper()
	if run.full != 1 || run.unchanged != 1 {
		t.Errorf("%s moved envoy_listener_registrations_total full by %d and unchanged by %d, want 1 each: an unchanged heartbeat whose fence failed runs the full path in the same request",
			what, run.full, run.unchanged)
	}
}

type roleReadStall struct {
	natsgo.KeyValue
	key      string
	bound    context.Context
	armed    atomic.Bool
	reached  chan struct{}
	released chan struct{}
	returned chan struct{}
	reach    sync.Once
	release  sync.Once
}

func stallRoleRead(t *testing.T, registry *store.Registry, key string) *roleReadStall {
	t.Helper()
	stall := &roleReadStall{KeyValue: registryRoleKV(t, registry), key: key, bound: testwait.Context(t), reached: make(chan struct{}), released: make(chan struct{}), returned: make(chan struct{})}
	stall.armed.Store(true)
	setRegistryRoleKV(t, registry, stall)
	t.Cleanup(stall.free)
	return stall
}

func (k *roleReadStall) free() { k.release.Do(func() { close(k.released) }) }

func (k *roleReadStall) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == k.key && k.armed.CompareAndSwap(true, false) {
		defer close(k.returned)
		k.reach.Do(func() { close(k.reached) })
		select {
		case <-k.released:
		case <-k.bound.Done():
		}
	}
	return k.KeyValue.Get(key)
}

func slowRenewal(t *testing.T, wire *causeWire, rig *causeRig, bounds *routeBounds, s *causeSession, key, what string, want causeWant, ended *atomic.Bool) (subscribeAnswer, time.Time) {
	t.Helper()
	stall := stallRoleRead(t, rig.harness.registry, key)
	started := bounds.Now()
	budgetEnds := started.Add(listenerSendRequestBudget)
	answer, _ := registerOnWire(t, wire, rig.sessionConsumerRig, rig.met, s, what, want, func() *httptest.ResponseRecorder {
		call := sendAsync(rig, http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body))
		if closedFirst(t, "the renewal's read of the claim to be held", stall.reached, call.done) {
			ended.Store(true)
			bounds.Set(budgetEnds)
		} else {
			t.Errorf("the plant did not take: %s renewed no claim of %s", what, key)
		}
		stall.free()
		testwait.Receive(t, what+" to be answered", call.done)
		if !stall.armed.Load() {
			testwait.Receive(t, "the held renewal read to return", stall.returned)
		}
		return call.recorder
	})
	return answer, budgetEnds
}

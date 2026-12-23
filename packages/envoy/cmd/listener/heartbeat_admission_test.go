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

// routeBounds is a listener's route clock (listenerDeps.clock) on a fake whose moment stands until
// the row moves it, which records each bound a route arms on it: the moment it was armed and the
// moment it ends. A row reads from them which budget a registration spent on what, and moves the
// fake to end one.
type routeBounds struct {
	*clocktest.Fake
	mu   sync.Mutex
	arms []routeBound
}

// routeBound is one bound a route armed: when, on the route's fake, and when it ends.
type routeBound struct {
	armed, due time.Time
}

// newRouteBounds puts d's routes on a routeBounds of their own, and the session delivery's consumer
// calls on a clock nothing moves (clocktest.Held), so no consumer call's bound is among the routes'
// and none ends by itself. It is called before the rig's first request.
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

// mark is how many bounds have been armed so far.
func (c *routeBounds) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.arms)
}

// since is every bound armed from mark from on.
func (c *routeBounds) since(from int) []routeBound {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]routeBound(nil), c.arms[from:]...)
}

// endBy moves the fake to each deadline pending on it, earliest first, until ctx has ended: a
// context armed on the fake ends at its deadline, as the passing of time ends it, after every bound
// due before it. It fails the row when ctx still runs with nothing pending left to move to. ctx
// must end within the move that reaches its deadline, as a context of the fake does, and so does a
// view that takes its Err from one (clock.WithShownDeadline).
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

// requireRegistrationBounds fails the row unless every bound armed from mark from on, by a
// registration that began at started, ends inside the registration's whole budget: the route's
// own (listenerSendRequestBudget), taken once at started and never again, and after it the
// known-session record's bound (knownRecordWriteBound), which its last read or write arms on its
// own. A bound of the record's span ends no later than both together, and so do the two a retry of
// the record's write arms at that window's own end (answerRegistration): its leader read's, at the
// end, and its write's, knownRecordLeaderRead before it. Every other bound ends no later than the
// route's budget, and none armed after started runs the whole of it, so a route budget taken again
// once the moment moved on fails the row, one that ends where a retry's bound does included.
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

// knownLeaderReads is a known-session bucket handle (session.WithKnownSessionBucketWrap) that
// answers each read from the bucket stream's leader itself (bus.LeaderReads), through a handle of
// the row's own connection to the same stream (open), after handing each read of the armed key to
// at: at is given the read's context and its count among that key's reads since the row armed it,
// may plant what must happen before the read is answered or hold the read, and answers the error
// the read answers in place of the leader's, nil to go on. after, where set, is told how each
// such read ended.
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

// wrap installs k over kv's legacy handle, which bus.KeyValue asks for each leader read
// (bus.LeaderReads); k holds no write, so kv's jetstream handle stays as it is.
func (k *knownLeaderReads) wrap(kv bus.KeyValue) bus.KeyValue {
	k.KeyValue = kv.Legacy()
	return bus.NewKeyValue(k, kv.WatchHandle(), kv.Streams())
}

// open opens the handle each leader read is answered through, on a connection of the row's own,
// once the store has opened the bucket.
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

// arm hands each leader read of key from now on to at, and tells after how each ended.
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

// admissionCase is one row of the admission's fence: rig A answers the session's heartbeats and
// holds its machine's durable binding, its session handle sees each entry write (entries) and its
// known-session store's leader reads are answered through reads, its routes are on a fake that
// records their bounds (bounds), and rig B is a second listener of the same server whose
// known-session store makes another principal's admission. The session holds role, so each
// registration renews its claim.
type admissionCase struct {
	*causeCase
	s       *causeSession
	role    string
	entries *bucketWriteProbe
	reads   *knownLeaderReads
	bounds  *routeBounds
	other   *causeRig
}

// admissionOther is the principal another admission of the session acts for: a service no
// registration of the session names.
const admissionOther = "service:admission-other"

// admitOther is another principal's admission of the session, through rig B's known-session store,
// which clears the principal the session's record names and so moves the record's revision. It
// runs inside a bucket call of rig A where the row plants it, so it reports a failure and returns.
func (a *admissionCase) admitOther(t *testing.T) {
	if _, err := a.other.known.AdmitRegistration(testwait.Context(t), a.s.id, admissionOther, nil, nil); err != nil {
		t.Errorf("admit another principal's registration of %s: %v", a.s.id, err)
	}
}

// admissionRun is what one heartbeat of the row did: its answer, the window it took on the wire,
// the moves of envoy_listener_registrations_total by path, and where the route's bounds and its
// fake stood as it began.
type admissionRun struct {
	recorder        *httptest.ResponseRecorder
	from            int
	full, unchanged int64
	bounds          int
	started         time.Time
}

// heartbeat sends s's heartbeat on rig A on a goroutine of its own and requires want of it by
// registerOnWire's two oracles; during, where set, runs on the test goroutine while the heartbeat
// is under way, given the call, and returns once it has done what the row does then.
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

// requireFullPathRequests fails the row unless the run's window on the wire holds the requests of
// the whole full path - its consumer call and its repair's read of the consumer (CONSUMER.INFO),
// and a read of the session's interest row - and renewals reads and writes of the session's claim.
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

// requireRefused fails the row unless the run was answered as the full path refuses a registration
// whose admission another one overtook: 503 with Retry-After: 1.
func requireRefused(t *testing.T, what string, run admissionRun) {
	t.Helper()
	if run.recorder.Code != http.StatusServiceUnavailable || run.recorder.Header().Get("Retry-After") != "1" {
		t.Errorf("%s was answered %d with Retry-After %q (%s), want 503 with Retry-After: 1", what, run.recorder.Code, run.recorder.Header().Get("Retry-After"), strings.TrimSpace(run.recorder.Body.String()))
	}
}

// requireBothPaths fails the row unless the run counted one registration on each path: the
// unchanged path's write, and the whole full path it fell back to.
func requireBothPaths(t *testing.T, what string, run admissionRun) {
	t.Helper()
	if run.full != 1 || run.unchanged != 1 {
		t.Errorf("%s moved envoy_listener_registrations_total full by %d and unchanged by %d, want 1 each: an unchanged heartbeat whose fence failed runs the full path in the same request",
			what, run.full, run.unchanged)
	}
}

// roleReadStall is a role bucket handle (setRegistryRoleKV) that holds the next direct read of one
// claim, once armed, until the row releases it: a renewal's read of the claim (store.Registry's
// RenewRoleClaims), which bus.BoundedOn waits on only until its caller's context ends. The held read
// waits on the test's own bound too, and then goes on to the bucket.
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

// stallRoleRead puts registry's role bucket behind a roleReadStall of key, armed.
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

// slowRenewal sends s's heartbeat on rig, whose routes are on bounds, with its renewal's read of the
// claim of key held until the route's budget has ended, and requires want of it by registerOnWire's
// two oracles. It answers the heartbeat's answer and the moment the route's budget ended on bounds.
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

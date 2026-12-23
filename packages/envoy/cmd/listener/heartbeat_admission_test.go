package main

// The fence an unchanged heartbeat reads last: another admission that changes the session's
// principal while the heartbeat runs, an admission that does not hold, the fence's own bound, and
// a renewal slow enough to spend the route's budget.

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/session"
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

func (c *routeBounds) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	c.record(at)
	return c.Fake.WithDeadlineCause(ctx, at, cause)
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

func newAdmissionCase(t *testing.T, name string) *admissionCase {
	t.Helper()
	url := testnats.URL(t)
	entries, reads := &bucketWriteProbe{}, &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{
		sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entries.wrap)},
		knownOptions:   []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)},
	}, "$JS.API.>", "$KV.>")
	leaderConn := reads.open(t, url)
	bounds := newRouteBounds(c.a.deps)
	// The production budget: a registration's own budget is the route's (registrationBudgetOr).
	c.a.deps.registrationBudget = 0
	a := &admissionCase{causeCase: c, role: "admission-" + name, entries: entries, reads: reads, bounds: bounds, other: c.second(t, causeRigConfig{})}
	c.wire.follows = []causeWireConn{
		{"the test's known-session leader-read connection", leaderConn.PublishMsg},
		{"the admitting listener's main connection", func(mark *natsgo.Msg) error { return a.other.harness.client.Connection().PublishMsg(mark) }},
	}
	a.s = newCauseSession(t, "admission_"+name, "notifications.team.admission")
	c.register(t, a.s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{a.s.id})
	causeClaim(t, c.a, a.s, a.role)
	c.fullThenUnchanged(t, a.s, "the session's claim of "+a.role)
	return a
}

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

// TestAnUnchangedHeartbeatAfterAnotherAdmissionChangedThePrincipalRunsTheFullPath holds the fence an
// unchanged heartbeat reads last. In the first row another principal's admission of the session,
// on a second listener, clears the principal of its known-session record once the heartbeat's own
// admission has read it and before its entry write is sent; in the second, after the entry write
// and the renewal, as the heartbeat's last leader read of the record is made. Each heartbeat runs
// the whole full path in the same request - its consumer call, its read of the interest row and its
// repair - renews the session's claim on each path, counts one registration on each path, and is
// refused as main refuses a registration whose admission another overtook, 503 with Retry-After:
// 1, inside the registration's whole budget. In the third row the admission does not hold, as
// another principal's admission between heartbeats leaves it, and the heartbeat runs the full path
// from the decision and is answered 200. In the fourth, on the production budget and a known-session
// record younger than session.KnownSessionRefreshAge, each last leader read of the record the
// heartbeat makes while its bound runs is held until that bound ends on the route's fake, and the
// fake must stand at that bound once the read has ended: the unchanged path's fence and the
// fallback's answer step, each on its own bound (knownRecordWriteBound), so one and two of those
// past the heartbeat's start, and the one retry of that step's write the record's window still
// holds (answerRegistration), whose read before its write ends with the write's bound,
// knownRecordLeaderRead before the window's end, and whose read after the failed write ends with
// the window. The heartbeat falls back to the whole full path, is answered 503 with Retry-After: 1,
// counts on each path, and arms no bound past listenerSendRequestBudget and knownRecordWriteBound
// together, so the route's budget is not taken again for the fallback.
func TestAnUnchangedHeartbeatAfterAnotherAdmissionChangedThePrincipalRunsTheFullPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"AnotherAdmissionBeforeTheEntryWrite", admissionRowBeforeEntryWrite},
		{"AnotherAdmissionAfterTheEntryWriteAndRenewal", admissionRowAfterRenewal},
		{"AnAdmissionThatDoesNotHold", admissionRowDoesNotHold},
		{"EachLastLeaderReadHeldToItsBoundOnTheProductionBudget", admissionRowLastReadsHeld},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func admissionRowBeforeEntryWrite(t *testing.T) {
	a := newAdmissionCase(t, "before_entry")
	var planted atomic.Bool
	a.entries.beforeUpdate = func(key string) {
		if key == a.s.id && planted.CompareAndSwap(false, true) {
			a.admitOther(t)
		}
	}
	what := "the heartbeat whose principal another admission cleared before its entry write"
	run := a.heartbeat(t, what, causeWant{path: causeFull, status: http.StatusServiceUnavailable}, nil)
	a.entries.beforeUpdate = nil
	if !planted.Load() {
		t.Fatalf("the plant did not take: %s sent no entry write", what)
	}
	requireCausePrincipalCleared(t, a.a.known, a.s)
	requireRefused(t, what, run)
	requireBothPaths(t, what, run)
	a.requireFullPathRequests(t, what, run, 2)
	a.bounds.requireRegistrationBounds(t, what, run.bounds, run.started)
	a.fullThenUnchanged(t, a.s, "the refusal of a heartbeat another admission overtook")
}

func admissionRowAfterRenewal(t *testing.T) {
	a := newAdmissionCase(t, "after_renewal")
	var planted atomic.Bool
	// The second leader read of the record in the heartbeat is its last, after its entry write
	// and its renewal; the first is its admission's.
	a.reads.arm(a.s.id, func(_ context.Context, n int) error {
		if n == 2 && planted.CompareAndSwap(false, true) {
			a.admitOther(t)
		}
		return nil
	}, nil)
	what := "the heartbeat whose principal another admission cleared after its entry write and renewal"
	run := a.heartbeat(t, what, causeWant{path: causeFull, status: http.StatusServiceUnavailable}, nil)
	a.reads.disarm()
	if !planted.Load() {
		t.Fatalf("the plant did not take: %s made no second leader read of its known-session record", what)
	}
	requireCausePrincipalCleared(t, a.a.known, a.s)
	requireRefused(t, what, run)
	requireBothPaths(t, what, run)
	a.requireFullPathRequests(t, what, run, 2)
	a.bounds.requireRegistrationBounds(t, what, run.bounds, run.started)
	a.fullThenUnchanged(t, a.s, "the refusal of a heartbeat another admission overtook")
}

func admissionRowDoesNotHold(t *testing.T) {
	a := newAdmissionCase(t, "not_held")
	a.admitOther(t)
	requireCausePrincipalCleared(t, a.a.known, a.s)
	what := "the heartbeat whose admission does not hold"
	run := a.heartbeat(t, what, wantFullPath, nil)
	if run.unchanged != 0 {
		t.Errorf("%s moved envoy_listener_registrations_total unchanged by %d, want none: an admission that does not hold sends the heartbeat to the full path at its decision", what, run.unchanged)
	}
	a.requireFullPathRequests(t, what, run, 1)
	a.bounds.requireRegistrationBounds(t, what, run.bounds, run.started)
	a.register(t, a.s, "the heartbeat after that full registration", wantUnchangedPath)
}

func admissionRowLastReadsHeld(t *testing.T) {
	a := newAdmissionCase(t, "last_reads_held")
	record, recorded := a.a.known.Get(a.s.id)
	if age := time.Since(time.UnixMilli(record.LastSeen)); !recorded || age >= session.KnownSessionRefreshAge {
		t.Fatalf("the session's known-session record is %+v (recorded %t), %s old; the row needs one younger than %s, which the full path's answer step confirms with a leader read rather than writes",
			record, recorded, age, session.KnownSessionRefreshAge)
	}
	// A held read hands the row its context, which ends at the read's own bound.
	type heldRead struct {
		n   int
		ctx context.Context
	}
	stalls := make(chan heldRead, 4)
	var held atomic.Int32
	bound := testwait.Context(t)
	// The first leader read is the admission's, answered; each one after it made while its bound
	// still runs is a last read of the record, held until that bound ends. A read made once its
	// bound has ended - a write's check of whether it landed, after its own bound - is answered with
	// that end at once, and is no last read.
	a.reads.arm(a.s.id, func(ctx context.Context, n int) error {
		if n == 1 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		held.Add(1)
		stalls <- heldRead{n: n, ctx: ctx}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-bound.Done():
			return errors.New("the held leader read outlasted the test")
		}
	}, nil)
	what := "the heartbeat whose last leader reads of its known-session record are each held past their own bound"
	// The ends of the held reads' bounds, in the order the reads are made (the test's doc names
	// them); the record's window ends at the route's budget and the record's bound together.
	started, recordBound := a.bounds.Now(), knownRecordWriteBound()
	window := started.Add(listenerSendRequestBudget).Add(recordBound)
	ends := []time.Time{started.Add(recordBound), started.Add(2 * recordBound), window.Add(-knownRecordLeaderRead), window}
	ended := 0
	run := a.heartbeat(t, what, causeWant{path: causeFull, status: http.StatusServiceUnavailable}, func(call *routeCall) {
		for {
			var stall heldRead
			stalled := false
			testwait.Until(t, "a last leader read of the record to be held, or the heartbeat to be answered", func() (string, bool) {
				select {
				case stall = <-stalls:
					stalled = true
					return fmt.Sprintf("leader read %d held", stall.n), true
				default:
				}
				select {
				case <-call.done:
					return "answered", true
				default:
				}
				return "neither", false
			})
			if !stalled {
				return
			}
			// A retry's reads end on the record's window, not on a bound of the record's span.
			a.bounds.endBy(t, stall.ctx, fmt.Sprintf("held leader read %d", stall.n))
			if ended < len(ends) && !a.bounds.Now().Equal(ends[ended]) {
				t.Errorf("held leader read %d ended with the route's fake %s past the heartbeat's start, want %s, the end of its own bound",
					stall.n, a.bounds.Now().Sub(started), ends[ended].Sub(started))
			}
			ended++
		}
	})
	a.reads.disarm()
	if got := held.Load(); got != 4 {
		t.Errorf("%s made %d last leader reads of its known-session record, want 4: the unchanged path's fence, the answer step of the full path it fell back to, and the one retry of that step's write the record's window still holds, its read before the write and its read after the failed write", what, got)
	}
	requireRefused(t, what, run)
	requireBothPaths(t, what, run)
	a.requireFullPathRequests(t, what, run, 2)
	a.bounds.requireRegistrationBounds(t, what, run.bounds, run.started)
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

// TestASlowRoleRenewalKeepsTheFinalFenceBudget holds the renewal of an unchanged heartbeat's role
// claim until the route's budget (listenerSendRequestBudget) has ended on the route's fake. The
// heartbeat's last leader read of its known-session record is then made on a bound of its own,
// armed once the route's budget has ended and ending knownRecordWriteBound after it, and answers:
// the heartbeat takes the unchanged path by registerOnWire's two oracles, its renewal's failure is
// recorded, and its answer is, byte for byte, the answer a full registration of the same body
// gives on a second listener whose renewal is held the same way, as main answers a registration
// whose renewal failed.
func TestASlowRoleRenewalKeepsTheFinalFenceBudget(t *testing.T) {
	t.Parallel()
	a := newAdmissionCase(t, "slow_renewal")
	key := store.RoleClaimKeyOf(a.role)
	second := a.second(t, causeRigConfig{})
	secondBounds := newRouteBounds(second.deps)

	type leaderRead struct {
		n           int
		afterBudget bool
		err         error
	}
	var mu sync.Mutex
	var reads []leaderRead
	var ended atomic.Bool
	a.reads.arm(a.s.id, func(context.Context, int) error { return nil }, func(n int, err error) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, leaderRead{n: n, afterBudget: ended.Load(), err: err})
	})
	mark := a.bounds.mark()
	what := "the unchanged heartbeat whose renewal outlasted the route's budget"
	unchanged, budgetEnds := slowRenewal(t, a.wire, a.a, a.bounds, a.s, key, what, wantUnchangedPath, &ended)
	a.reads.disarm()

	mu.Lock()
	last := leaderRead{n: -1}
	if len(reads) > 0 {
		last = reads[len(reads)-1]
	}
	t.Logf("%s made these leader reads of its known-session record: %+v", what, reads)
	mu.Unlock()
	if last.n < 0 || !last.afterBudget || last.err != nil {
		t.Errorf("%s's last leader read of its known-session record was %+v, want one made after the route's budget ended, and answered", what, last)
	}
	ownBound := false
	for _, bound := range a.bounds.since(mark) {
		if !bound.armed.Before(budgetEnds) && bound.due.Equal(bound.armed.Add(knownRecordWriteBound())) {
			ownBound = true
		}
	}
	if !ownBound {
		t.Errorf("%s armed no bound of %s once the route's budget had ended: the last leader read had no bound of its own (bounds %+v)", what, knownRecordWriteBound(), a.bounds.since(mark))
	}
	if _, recorded := a.a.harness.registry.RenewalFailedWithin(key, a.s.id, roleClaimLiveWindow(a.a.deps)); !recorded {
		t.Errorf("the plant did not take: %s recorded no failed renewal of %s", what, key)
	}

	var secondEnded atomic.Bool
	full, _ := slowRenewal(t, a.wire, second, secondBounds, a.s, key,
		"a second listener's full registration of the same body whose renewal outlasted the route's budget", wantFullPath, &secondEnded)
	requireSameAnswer(t, unchanged, full)
}

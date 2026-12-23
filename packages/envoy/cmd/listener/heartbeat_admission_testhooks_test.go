//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

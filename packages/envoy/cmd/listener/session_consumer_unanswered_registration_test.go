package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A registration whose row is rewritten under every plan it makes is answered the
// bus-unavailable 503, and the last plan it filtered the consumer on is one it never stored:
// the writer that won the row holds topics that filter leaves out, and a message stored on one
// of them would be lost at the cost fenceFilterWrite's doc states. The registration sets the
// filter back to the row the bucket holds before it answers.
func TestARegistrationEveryPlanOfWhichIsOutrunLeavesTheConsumerFilteredOnTheStoredRow(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_outrun_filter"
	passes := 0
	rig.deps.consumers.beforeRegister = func() {
		passes++
		topic := fmt.Sprintf("notifications.dispatch.issue.OUTRUNFILTER-%d.>", passes)
		if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
			t.Errorf("store %s under the registration's plan: %v", topic, err)
		}
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(consumerRegistration(sessionID, "epoch-1", "notifications.team.outrunfilter"))))
	rig.deps.consumers.beforeRegister = nil

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", recorder.Code, recorder.Body.String())
	}
	requireFilteredOnStoredRow(t, rig, sessionID)
	rig.store(t, "notifications.dispatch.issue.OUTRUNFILTER-3.comment")
	rig.store(t, "notifications.team.outrunfilter")
	rig.awaitPending(t, sessionID, 1)
}

// A registration whose session entry could not be written leaves its interest row stored and
// nothing telling another reader the session is here, so the repair that reads that record
// makes none: the filter it set stands over whatever row landed after it. It holds that filter
// to the row the bucket holds before it answers, as the confirm of an answered registration
// does.
func TestARegistrationWhoseEntryWriteFailsLeavesTheConsumerFilteredOnTheStoredRow(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_entry_write_filter"
	const followed = "notifications.dispatch.issue.ENTRYFAILKEPT.>"
	const added = "notifications.dispatch.issue.ENTRYFAILADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))

	rig.harness.sessions.StopWatch()

	var once sync.Once
	swapSessionBucket(t, rig.deps.consumers, rig.harness.sessions, func(kv nats.KeyValue) nats.KeyValue {
		return refusingEntryKV{KeyValue: kv, before: func() {
			once.Do(func() {
				if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
					t.Errorf("store %s on the session's row: %v", added, err)
				}
			})
		}}
	})

	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(consumerRegistration(sessionID, "epoch-1", followed))))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "session registry unavailable") {
		t.Fatalf("status = %d, body = %s; want the 503 of a session entry that could not be written", recorder.Code, recorder.Body.String())
	}

	requireFilteredOnStoredRow(t, rig, sessionID)
	rig.store(t, "notifications.dispatch.issue.ENTRYFAILADD.comment")
	rig.awaitPending(t, sessionID, 1)
}

const budgetEndedLine = "session consumer filter left unchanged: the filter write's budget had ended before the write began; the session's next heartbeat sets it"

// A registration whose budget ends before its row is written is answered 503, and the settle
// behind it, handed that same ended budget (registerSession), says the budget had ended. It does
// not say the session's lock was not free: nothing held that lock. The budget ends between the
// registration's consumer call and its row write.
func TestAnUnansweredRegistrationWhoseBudgetEndedSaysSoAndBlamesNoLock(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_budget_ended_settle"
	fake := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	var once sync.Once
	rig.deps.consumers.afterRegisterFilter = func() {
		once.Do(func() { fake.Advance(sendRequestBudget) })
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
	rig.deps.consumers.afterRegisterFilter = nil

	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), context.DeadlineExceeded.Error()) {
		t.Fatalf("status = %d, body = %s; want the 503 of a registration whose budget ended", recorder.Code, recorder.Body.String())
	}
	rig.requireOneLogLine(t, "WARN", budgetEndedLine, sessionID, map[string]any{
		"after": filterAfterUnansweredRegistration,
		"error": context.DeadlineExceeded.Error(),
	})
	if lines := rig.logLines(t, lockNotFreeLine, sessionID); len(lines) != 0 {
		t.Fatalf("the settle logged %q though nothing held the session's lock: %v", lockNotFreeLine, lines)
	}
}

const consumerLockLine = "session consumer call not made: the session's lock was not free within the consumer call's budget; the registration is refused"

const consumerCallFailedLine = "session consumer call failed; the registration is refused"

// A registration whose session's lock another call holds for the whole of its consumer call's
// budget is refused 503 consumer_error, and logs one WARN that names the lock. It sent no consumer
// call, so it logs no failed call and settles no filter. A registration that finds the lock free
// logs no lock line.
func TestARegistrationWhoseSessionLockIsHeldPastItsCallBudgetIsRefusedNamingTheLock(t *testing.T) {
	t.Parallel()
	register := func(rig *sessionConsumerRig, sessionID string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
			strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		return recorder
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_lock_held_registration"
		rig := newSessionConsumerRig(t)
		holdRouteBounds(rig.deps)
		fake := clocktest.New(time.Now())
		rig.deps.consumers.clock = fake
		locks := &rig.deps.consumers.locks
		unlock := locks.lock(sessionID)
		defer unlock()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- register(rig, sessionID) }()
		testwait.Until(t, "the registration of "+sessionID+" to wait for the session's lock", func() (int, bool) {
			users := lockUsers(locks, sessionID)
			return users, users >= 2
		})
		fake.Advance(rig.deps.consumers.registrationCallBudgetOr())
		recorder := testwait.Receive(t, "the registration's answer", answered)
		if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), deliveryReasonConsumerError) {
			t.Fatalf("status = %d, body = %s; want the 503 %s of a registration whose session's lock was held", recorder.Code, recorder.Body.String(), deliveryReasonConsumerError)
		}
		rig.requireOneLogLine(t, "WARN", consumerLockLine, sessionID, map[string]any{"error": context.DeadlineExceeded.Error()})
		for _, line := range []string{consumerCallFailedLine, budgetEndedLine, lockNotFreeLine} {
			if lines := rig.logLines(t, line, sessionID); len(lines) != 0 {
				t.Fatalf("the registration logged %q though it sent no consumer call: %v", line, lines)
			}
		}
	})
	t.Run("free", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_lock_free_registration"
		rig := newSessionConsumerRig(t)
		holdRouteBounds(rig.deps)
		if recorder := register(rig, sessionID); recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s; want 200", recorder.Code, recorder.Body.String())
		}
		if lines := rig.logLines(t, consumerLockLine, sessionID); len(lines) != 0 {
			t.Fatalf("the registration logged %q though the lock was free: %v", consumerLockLine, lines)
		}
	})
}

// A registration this listener did not answer settles its consumer's filter on the row a writer
// stored under that settle's own write, and not on the row the settle read: the settle is
// fenced like every other write of the stored row's filter, so the pass it makes after reading
// the bucket again is what takes the consumer to the newest row (fenceFilterWrite,
// storedFilterStep).
//
// The case above moves the row before the settle reads it, where the one write that read the
// bucket is already the newest row's. Here the row moves inside that write, between its read and
// its consumer call, which is where a registration answered on another listener lands: nothing
// outside the fence reads the consumer again, so a settle of a single pass would leave the
// filter of the row that writer replaced, and the session would be left answered for a topic its
// consumer does not filter on until its next heartbeat.
func TestARegistrationThisListenerDidNotAnswerSettlesOnTheRowStoredUnderItsWrite(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_entry_write_settle_fence"
	const followed = "notifications.dispatch.issue.SETTLEFENCEKEPT.>"
	const added = "notifications.dispatch.issue.SETTLEFENCEADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))

	rig.harness.sessions.StopWatch()
	swapSessionBucket(t, rig.deps.consumers, rig.harness.sessions, func(kv nats.KeyValue) nats.KeyValue {
		return refusingEntryKV{KeyValue: kv, before: func() {}}
	})
	var once sync.Once
	rig.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() {
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
				t.Errorf("store %s on the session's row: %v", added, err)
			}
		})
	}

	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(consumerRegistration(sessionID, "epoch-1", followed))))
	rig.deps.consumers.afterStoredRowRead = nil
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "session registry unavailable") {
		t.Fatalf("status = %d, body = %s; want the 503 of a session entry that could not be written", recorder.Code, recorder.Body.String())
	}

	requireFilteredOnStoredRow(t, rig, sessionID)
	rig.store(t, "notifications.dispatch.issue.SETTLEFENCEADD.comment")
	rig.awaitPending(t, sessionID, 1)
}

// That settle reads the session's row from the bucket and never from this listener's cache
// (storedTopics), so the topic a registration on another listener stored before the settle read
// is kept even where the fence behind the settle can read the bucket no further: the filter the
// settle writes is the newest row's when it is made and not one a corrective pass made right.
//
// The case above cannot say which of the two kept it, since a settle built from the cache is
// corrected by the fence reading the bucket after it. So here the other listener's registration
// lands in the window before the session entry's write, with this listener's watch stopped from
// before its own registration, which stands for a watch that has not delivered that row yet;
// and the connection this listener's registry reads the bucket through is closed once the
// settle has read it, so nothing of this listener corrects what the settle wrote.
func TestARegistrationThisListenerDidNotAnswerSettlesOnTheBucketsRowWhereTheFenceReadsNoFurther(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	other := newSessionConsumerRig(t)
	const sessionID = "ses_entry_write_settle_read"
	const followed = "notifications.dispatch.issue.SETTLEREADKEPT.>"
	const added = "notifications.dispatch.issue.SETTLEREADADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	rig.harness.registry.StopWatch()

	rig.harness.sessions.StopWatch()
	var stored sync.Once
	swapSessionBucket(t, rig.deps.consumers, rig.harness.sessions, func(kv nats.KeyValue) nats.KeyValue {
		return refusingEntryKV{KeyValue: kv, before: func() {
			stored.Do(func() { other.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed, added)) })
		}}
	})
	var closed sync.Once
	rig.deps.consumers.afterStoredRowRead = func() {
		closed.Do(rig.harness.client.Close)
	}

	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(consumerRegistration(sessionID, "epoch-1", followed))))
	rig.deps.consumers.afterStoredRowRead = nil
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "session registry unavailable") {
		t.Fatalf("status = %d, body = %s; want the 503 of a session entry that could not be written", recorder.Code, recorder.Body.String())
	}

	row, newest, err := other.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || !slices.Contains(row.Topics, added) {
		t.Fatalf("the bucket's row is %+v (%v), want %s among its topics: the registration on the other listener was answered 200 for it", row, err, added)
	}
	wrote := requireFenceReadFailureLogged(t, rig, sessionID)
	requireKeptTheBucketsRow(t, other, sessionID, "settle", wrote, newest,
		"notifications.dispatch.issue.SETTLEREADADD.comment", followed, added)
}

type refusingEntryKV struct {
	nats.KeyValue
	before func()
}

func (kv refusingEntryKV) Put(string, []byte) (uint64, error) { return kv.refuse() }

func (kv refusingEntryKV) Create(string, []byte) (uint64, error) { return kv.refuse() }

func (kv refusingEntryKV) Update(string, []byte, uint64) (uint64, error) { return kv.refuse() }

func (kv refusingEntryKV) refuse() (uint64, error) {
	kv.before()
	return 0, fmt.Errorf("injected session entry write failure")
}

func requireFilteredOnStoredRow(t *testing.T, rig *sessionConsumerRig, sessionID string) {
	t.Helper()
	stored, _, err := rig.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row of %s: %v", sessionID, err)
	}
	want := bus.SessionConsumerFilters(sessionConsumerFilter(sessionID, stored.Topics))
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("the consumer of %s filters on %v, want %v, the topics of the row the bucket holds", sessionID, got, want)
	}
}

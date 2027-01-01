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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
		if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), refusal.ConsumerError.String()) {
			t.Fatalf("status = %d, body = %s; want the 503 %s of a registration whose session's lock was held", recorder.Code, recorder.Body.String(), refusal.ConsumerError)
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

//nolint:paralleltest // every consumer read of the process shares the count of open repeats.
func TestARegistrationThatWaitsBehindAnUnansweredConsumerReadIsAccepted(t *testing.T) {
	const sessionID = "ses_waits_behind_a_read"
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	name, _ := bus.SessionConsumerName(sessionID)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name)
	fake := clocktest.New(time.Now())
	rig := newSessionConsumerRigWithConnections(t, client, url, relay.URL(), nil, []bus.ConnectOption{bus.WithClock(fake)})
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	relay.Arm(2)
	start := fake.Now()
	written := make(chan error, 1)
	go func() {
		written <- rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.harness.registry, rig.harness.sessions, sessionID, filterAfterUnansweredRegistration)
	}()
	testwait.Until(t, "the filter write's consumer read", func() (int, bool) { sent := relay.Sent(); return sent, sent == 1 })
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
			strings.NewReader(consumerRegistration(sessionID, "epoch-1", "notifications.team.waitsforthelock"))))
		answered <- recorder
	}()
	testwait.Until(t, "the registration to wait for the session's lock", func() (int, bool) {
		users := lockUsers(&rig.deps.consumers.locks, sessionID)
		return users, users >= 2
	})
	for i, after := range []time.Duration{2 * time.Second, 3 * time.Second} {
		fake.AwaitArmedAt(t, "the read's next repeat", start.Add(after))
		fake.Set(start.Add(after))
		testwait.Until(t, "the repeat to be sent", func() (int, bool) { sent := relay.Sent(); return sent, sent >= i+2 })
	}
	if err := testwait.Receive(t, "the filter write whose read stayed unanswered twice", written); err != nil {
		t.Errorf("the filter write = %v, want it made", err)
	}
	if recorder := testwait.Receive(t, "the answer of the registration that waited for the lock", answered); recorder.Code != http.StatusOK {
		t.Errorf("the registration = %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if lines := rig.logLines(t, consumerLockLine, sessionID); len(lines) != 0 {
		t.Errorf("the listener logged %v, want no registration refused at the lock", lines)
	}
}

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
	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), sessionConsumerFilter(sessionID, stored.Topics))
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("the consumer of %s filters on %v, want %v, the topics of the row the bucket holds", sessionID, got, want)
	}
}

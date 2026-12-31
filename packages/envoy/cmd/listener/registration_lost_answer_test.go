//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	errAnswerLost       = errors.New("the write landed and its answer was lost with the connection")
	errNeverReached     = errors.New("the connection is still down: this attempt never reached the server")
	errLeaderReadFailed = errors.New("the known-session leader read failed")
)

type lostAnswerRig struct {
	*brokerRig
	rows       *rowReads
	knownReads *rowReads
	clk        *clocktest.Fake
	final      time.Time
	arms       atomic.Int32
}

func newLostAnswerRig(t *testing.T) *lostAnswerRig {
	t.Helper()
	const budget = 3 * time.Second
	knownReads := &rowReads{}
	r := &lostAnswerRig{brokerRig: newRegistrationKeyRig(t, session.WithKnownSessionBucketWrap(knownReads.wrap)), knownReads: knownReads, clk: clocktest.New(time.Now())}
	r.rows = readRowsThrough(t, r.brokerRig)
	r.deps.clock, r.deps.registrationBudget = r.clk, budget
	registerForContinuity(t, r.brokerRig, continuityRegistration{r.handler, r.caller, "lost-box",
		boxClaims("ada@example.com", "lost-box", r.caller), ""}, http.StatusOK)
	r.final = r.clk.Now().Add(budget + knownRecordWriteBound())
	return r
}

func readRowsThrough(t *testing.T, rig *brokerRig) *rowReads {
	t.Helper()
	rows := &rowReads{}
	registry, err := store.Open(testwait.Context(t), rig.deps.client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)), store.WithBucketWrap(rows.wrap))
	if err != nil {
		t.Fatalf("open the interest registry through the row reads: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("warm the interest registry: %v", err)
	}
	rig.deps.registry, rig.deps.delivery.registry = registry, registry
	return rows
}

func (r *lostAnswerRig) land(t *testing.T, value []byte) error {
	editKnownRecord(t, r.brokerRig, func(record map[string]json.RawMessage) {
		clear(record)
		if err := json.Unmarshal(value, &record); err != nil {
			t.Errorf("land the lost write: %v", err)
		}
	})
	return errAnswerLost
}

func (r *lostAnswerRig) armLeaderRead(before func(context.Context), fail error) {
	r.arms.Add(1)
	r.knownReads.arm(registrationKeySession, before, fail, nil)
}

func (r *lostAnswerRig) failLeaderRead() {
	r.armLeaderRead(nil, errLeaderReadFailed)
}

func (r *lostAnswerRig) retriedAfter(t *testing.T, firstError string) bool {
	t.Helper()
	for _, line := range logtest.JSONLines(t, r.logs.String()) {
		errText, _ := line["error"].(string)
		if line["msg"] == "listener known-session record write sent again: no answer settled the attempt before" && line["attempt"] == float64(2) && strings.Contains(errText, firstError) {
			return true
		}
	}
	return false
}

type lostAnswerWrite func(t *testing.T, r *lostAnswerRig, value []byte) error

func landsItsOwnWrite(t *testing.T, r *lostAnswerRig, value []byte) error {
	return r.land(t, value)
}

func landsAndFailsItsLeaderRead(t *testing.T, r *lostAnswerRig, value []byte) error {
	r.failLeaderRead()
	return r.land(t, value)
}

func landsACompetingWrite(t *testing.T, r *lostAnswerRig, value []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		return err
	}
	fields["proof_hash"] = json.RawMessage(`"` + strings.Repeat("0", 64) + `"`)
	competing, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return r.land(t, competing)
}

func reachesTheServer(*testing.T, *lostAnswerRig, []byte) error { return nil }

func neverReachesTheServer(*testing.T, *lostAnswerRig, []byte) error { return errNeverReached }

func failsTheReconcile(_ *testing.T, r *lostAnswerRig, _ []byte) error {
	r.arms.Add(1)
	r.rows.arm(registrationKeySession, nil, errors.New("the reconcile's interest row read failed"), nil)
	return nil
}

func stallsTheReconcilePastFinal(t *testing.T, r *lostAnswerRig, _ []byte) error {
	r.arms.Add(1)
	r.rows.arm(registrationKeySession, func(ctx context.Context) {
		r.clk.Set(r.final.Add(100 * time.Millisecond))
		testwait.Receive(t, "the reconcile's end at final", ctx.Done())
	}, nil, nil)
	return nil
}

func failsItsLeaderReadBeforeTheReconcileReads(_ *testing.T, r *lostAnswerRig, _ []byte) error {
	r.arms.Add(1)
	r.knownReads.arm(registrationKeySession, nil, nil, func() {
		r.armLeaderRead(func(context.Context) { r.armLeaderRead(nil, nil) }, errLeaderReadFailed)
	})
	return nil
}

func losesItsAnswerAndFailsItsLeaderRead(_ *testing.T, r *lostAnswerRig, _ []byte) error {
	r.failLeaderRead()
	return errNeverReached
}

func noTimeLeftToRetry(r *lostAnswerRig) {
	r.deps.consumers.beforeAnswer = func() { r.clk.Set(r.final.Add(-knownRecordRetryFirst - knownRecordLeaderRead)) }
}

func spendsTheBudget(r *lostAnswerRig) {
	r.deps.afterRegistrationUnlock = func(string) { r.clk.Set(r.final.Add(-knownRecordWriteBound())) }
}

func TestARekeyWhoseAnswerWasLostStillWritesItsAuditLine(t *testing.T) {
	once := func(n int32) bool { return n == 1 }
	twice := func(n int32) bool { return n == 2 }
	retried := func(n int32) bool { return n >= 2 }
	for _, row := range []struct {
		name         string
		setup        func(r *lostAnswerRig)
		first        lostAnswerWrite
		retry        lostAnswerWrite
		status       int
		writes       func(int32) bool
		retriedAfter string
		audits       int
	}{
		{name: "its retry finds its own write standing", first: landsItsOwnWrite, retry: reachesTheServer, status: http.StatusOK, writes: twice, audits: 1},
		{name: "its retry finds its own write standing after the registration spent its budget", setup: spendsTheBudget, first: landsItsOwnWrite, retry: reachesTheServer, status: http.StatusOK, writes: twice, audits: 1},
		{name: "every retry's answer is lost too", first: landsItsOwnWrite, retry: neverReachesTheServer, status: http.StatusServiceUnavailable, writes: retried, audits: 1},
		{name: "a competing write of the same key landed instead", first: landsACompetingWrite, retry: reachesTheServer, status: http.StatusOK, writes: twice},
		{name: "its retry finds its own write standing and the reconcile runs past final", first: landsItsOwnWrite, retry: stallsTheReconcilePastFinal, status: http.StatusServiceUnavailable, writes: twice, audits: 1},
		{name: "a competing write landed instead and the reconcile runs past final", first: landsACompetingWrite, retry: stallsTheReconcilePastFinal, status: http.StatusServiceUnavailable, writes: twice},
		{name: "its first write finds itself standing with no time left to retry", setup: noTimeLeftToRetry, first: landsItsOwnWrite, status: http.StatusServiceUnavailable, writes: once, audits: 1},
		{name: "a competing write landed on its first attempt with no time left to retry", setup: noTimeLeftToRetry, first: landsACompetingWrite, status: http.StatusServiceUnavailable, writes: once},
		{name: "its write is answered and the reconcile then fails", first: failsTheReconcile, status: http.StatusServiceUnavailable, writes: once, audits: 1},
		{name: "its first leader read proves the write and the retry's leader read fails", first: landsItsOwnWrite, retry: failsItsLeaderReadBeforeTheReconcileReads, status: http.StatusServiceUnavailable, writes: twice, audits: 1},
		{name: "its retry's answer is lost too and the retry's leader read fails", first: landsItsOwnWrite, retry: losesItsAnswerAndFailsItsLeaderRead, status: http.StatusServiceUnavailable, writes: retried, audits: 1},
		{name: "its first leader read fails and its retry's leader read proves the write", first: landsAndFailsItsLeaderRead, retry: reachesTheServer, status: http.StatusOK, writes: twice, retriedAfter: errLeaderReadFailed.Error(), audits: 1},
		{name: "its first attempt never reaches the server and every retry lands and loses its answer", first: neverReachesTheServer, retry: landsItsOwnWrite, status: http.StatusServiceUnavailable, writes: retried, retriedAfter: errNeverReached.Error(), audits: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newLostAnswerRig(t)
			restored := ciphertokentest.NewCaller(t)
			const principal = "person:ada@example.com"
			var down atomic.Bool
			var attempts atomic.Int32
			down.Store(true)
			r.deps.known.SetRegistrationWriteFault(func(_ context.Context, id string, value []byte) error {
				switch {
				case id != registrationKeySession || !down.Load():
					return nil
				case attempts.Add(1) == 1:
					return row.first(t, r, value)
				case row.retry == nil:
					t.Errorf("the registration wrote its record again; the row gives no retry")
					return nil
				}
				return row.retry(t, r, value)
			})
			t.Cleanup(func() { r.deps.known.SetRegistrationWriteFault(nil) })
			if row.setup != nil {
				row.setup(r)
			}
			restore := continuityRegistration{r.handler, restored, "restored-host", boxClaims("ada@example.com", "restored-host", restored), ""}
			registerForContinuity(t, r.brokerRig, restore, row.status)
			r.deps.consumers.beforeAnswer, r.deps.afterRegistrationUnlock = nil, nil
			if got := attempts.Load(); !row.writes(got) {
				t.Fatalf("the registration made %d record writes", got)
			}
			if row.retriedAfter != "" && !r.retriedAfter(t, row.retriedAfter) {
				t.Fatalf("control: no retry was sent after a first attempt whose error names %q", row.retriedAfter)
			}
			if ran, armed := r.rows.leader.Load()+r.knownReads.leader.Load(), r.arms.Load(); ran != armed {
				t.Fatalf("control: %d of the %d leader reads the row armed ran", ran, armed)
			}
			record, found, err := r.deps.known.Read(context.Background(), registrationKeySession)
			if err != nil || !found || record.KeyThumbprint != restored.JKT() {
				t.Fatalf("the leader does not hold the new key: %+v, %t, %v", record, found, err)
			}
			down.Store(false)
			if proof := registerForContinuity(t, r.brokerRig, restore, http.StatusOK); proof == "" {
				t.Fatal("the host's next registration got no registration proof")
			}
			if row.audits == 0 {
				if got := len(rekeyAudits(t, r.brokerRig)); got != 0 {
					t.Fatalf("the registration wrote %d audit lines for a write it did not land", got)
				}
				return
			}
			requireRekeyAudit(t, r.brokerRig, principal, principal, r.caller.JKT(), restored.JKT())
		})
	}
}

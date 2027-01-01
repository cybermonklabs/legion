//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKnownRecordWriteThatStallsPastItsBoundLandsOnARetryInTheWindow(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	clock := rig.stillClock()
	start := clock.Now()
	const sessionID = "ses_record_retry_lands"
	var attempts atomic.Int32
	stalled := make(chan struct{}, 1)
	rig.known.SetRegistrationWriteFault(func(ctx context.Context, id string, _ []byte) error {
		if id != sessionID || attempts.Add(1) > 1 {
			return nil
		}
		stalled <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
		answers <- recorder
	}()
	testwait.Receive(t, "the registration's first record write to stall", stalled)
	clock.Advance(knownRecordWriteBound())
	recorder := testwait.Receive(t, "the registration's answer after its record write was sent again", answers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose first record write stalled answered %d %s; want the 200 of the retry that landed", recorder.Code, recorder.Body.String())
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the stalled one and one retry", got)
	}
	if revision := rig.revision(t, sessionID); revision == 0 {
		t.Fatalf("the registration answered 200 %s with no known-session record in the bucket", recorder.Body.String())
	}
	if final := start.Add(rig.deps.registrationBudgetOr() + knownRecordWriteBound()); clock.Now().After(final) {
		t.Fatalf("the route's clock reads %v at the answer, past the record's window, which ends at %v", clock.Now(), final)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record write sent again: no answer settled the attempt before", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d retry lines; want one:\n%s", len(lines), rig.harness.logs.String())
	}
}

func TestAStalledRecordWriteAndARefusedRetryStillLeaveTheLeaderReadItsTime(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	clock := rig.stillClock()
	const sessionID = "ses_record_retry_refused"
	first := httptest.NewRecorder()
	rig.mux.ServeHTTP(first, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.first")))
	if first.Code != http.StatusOK {
		t.Fatalf("the session's first registration answered %d %s; want 200", first.Code, first.Body.String())
	}
	start := clock.Now()
	final := start.Add(rig.deps.registrationBudgetOr() + knownRecordWriteBound())
	var attempts atomic.Int32
	stalled := make(chan int32, 2)
	refuse := make(chan struct{})
	var refused sync.Once
	t.Cleanup(func() { refused.Do(func() { close(refuse) }) })
	rig.known.SetRegistrationWriteFault(func(ctx context.Context, id string, _ []byte) error {
		if id != sessionID {
			return nil
		}
		attempt := attempts.Add(1)
		stalled <- attempt
		if attempt == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		<-refuse
		return fmt.Errorf("%w: the bucket refused the retry in this test", bus.ErrRefused)
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.second")))
		answers <- recorder
	}()
	if attempt := testwait.Receive(t, "the registration's first record write to stall", stalled); attempt != 1 {
		t.Fatalf("attempt %d stalled first", attempt)
	}
	clock.Advance(knownRecordWriteBound())
	if attempt := testwait.Receive(t, "the registration's retry to stall", stalled); attempt != 2 {
		t.Fatalf("attempt %d stalled second", attempt)
	}
	clock.AwaitArmedAt(t, "the retry's write bound, knownRecordLeaderRead before the record's window ends", final.Add(-knownRecordLeaderRead))
	clock.Set(final.Add(-knownRecordLeaderRead - time.Millisecond))
	refused.Do(func() { close(refuse) })
	recorder := testwait.Receive(t, "the registration's answer after its refused retry", answers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration answered %d %s; want the 200 of a record that stands, read by the leader read after the refused retry", recorder.Code, recorder.Body.String())
	}
	if clock.Now().After(final) {
		t.Fatalf("the route's clock reads %v at the answer, past the record's window, which ends at %v", clock.Now(), final)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the stalled one and the refused retry", got)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record not written; the record that stands names this registration's principal", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d lines of a record that stands; want one:\n%s", len(lines), rig.harness.logs.String())
	}
}

func TestARecordWriteThatLandedAndLostItsAnswerIsAnswered200AfterItsRetry(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	rig.stillClock()
	const sessionID = "ses_record_answer_lost"
	var attempts atomic.Int32
	var landing atomic.Bool
	var firstRevision atomic.Uint64
	rig.known.SetRegistrationWriteFault(func(ctx context.Context, id string, _ []byte) error {
		if id != sessionID || landing.Load() || attempts.Add(1) > 1 {
			return nil
		}
		landing.Store(true)
		defer landing.Store(false)
		admission, err := rig.known.AdmitRegistration(ctx, sessionID, "", nil, nil)
		if err == nil {
			err = rig.known.RecordRegistrationWithin(ctx, admission, session.KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.lost", contracts.LegacyAgentSubject(sessionID)}}, nil)
		}
		if err != nil {
			return fmt.Errorf("the row could not land the first attempt: %w", err)
		}
		if entry, err := rig.kv.Get(sessionID); err == nil {
			firstRevision.Store(entry.Revision())
		}
		return errors.New("the write landed and its answer was lost with the connection")
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.lost")))
	landed := firstRevision.Load()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose first write landed and lost its answer answered %d %s; want 200", recorder.Code, recorder.Body.String())
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the lost one and its retry", got)
	}
	if landed == 0 {
		t.Fatalf("the first attempt of %s landed no record the row could read", sessionID)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record write sent again: no answer settled the attempt before", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d retry lines; want one:\n%s", len(lines), rig.harness.logs.String())
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record not written; the record that stands names this registration's principal", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d lines of a record that stands; want one:\n%s", len(lines), rig.harness.logs.String())
	}
	if got := rig.revision(t, sessionID); got != landed {
		t.Fatalf("the record of %s moved from revision %d to %d; want the record the first attempt wrote left as it is", sessionID, landed, got)
	}
}

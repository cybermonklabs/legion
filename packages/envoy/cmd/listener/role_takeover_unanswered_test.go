package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A takeover claim whose record's write the bus does not answer writes no claim, and the claim
// route answers it as it answers the claim's own write the bus did not answer (writeStoreError):
// 503 with Retry-After: 1, and an error that opens with busUnansweredPrefix and then names the
// takeover record. The bus is real: the listener's connection goes through a relay that drops
// every publish on the takeover lane (bus.TakeoverSubjectPrefix), so the server never sees the
// record's write and nothing answers it, while every other call of the claim is answered. The
// previous holder keeps the role, and the stream holds no record of it. The record's write window
// (takeoverRecordWindow) runs on the listener's clock, a fake the row moves past that window once
// the write has armed it, so the claim is answered then rather than a second of real time later.
//
// The control: before the relay stalls the lane, a takeover of a second role through the same
// relay is granted, and the stream holds its one record, so the row's read of the records would
// see one that the server stored.
func TestATakeoverRecordWriteTheBusDidNotAnswerIsAnsweredAsTheBusUnanswered(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := startSubjectStallRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, answeredClient(t, bus.WithReplicas(1), bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())))...)
	if err != nil {
		t.Fatalf("connect the listener through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigOn(t, client, url)
	// The routes' bounds hold on a clock nothing moves (holdRouteBounds). Until the row sets the
	// listener's clock, the bounds of the listener's configuration hold on a clock nothing moves
	// too (holdRigDeliveryBounds). The client's own wait for a stored publish's acknowledgement
	// holds on a clock nothing moves as well (bus.WithPublishAcknowledgementClock, at the connect
	// above), so the control's takeover record is answered by the server however late it stores
	// it, and what answers the row's own claim is the record's write window, on the listener's
	// clock below.
	holdRouteBounds(rig.deps)
	holdRigDeliveryBounds(t, rig)
	const role, previous, claimant = "unanswered-record", "ses_unanswered_previous", "ses_unanswered_claimant"
	rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
	rig.subscribe(t, consumerRegistration(claimant, "epoch-1"))
	grantRoleClaim(t, rig.mux, previous, role, "", false)

	const recorded = "unanswered-record-control"
	grantRoleClaim(t, rig.mux, previous, recorded, "", false)
	grantRoleClaim(t, rig.mux, claimant, recorded, "", false)
	if records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), recorded); err != nil || len(records) != 1 {
		t.Fatalf("control: the stream holds %d takeover records of %s (%v), want the one its takeover through the relay wrote", len(records), recorded, err)
	}

	relay.stall(bus.TakeoverSubjectPrefix)
	// The claim route reads the listener's configuration when the request comes (deps.delivery),
	// so the row's own clock is set on it now, in place of the held one, after the control's
	// handovers took their copies of it.
	recordClock := clocktest.New(time.Now())
	rig.deps.delivery.clock = recordClock
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postRoleClaim(rig.mux, claimant, role, "", false) }()
	recordClock.AwaitArmedAt(t, "the takeover record's write window (takeoverRecordWindow) armed on the listener's clock", recordClock.Now().Add(takeoverRecordWindow))
	recordClock.Advance(takeoverRecordWindow)
	recorder := testwait.Receive(t, "the takeover claim's answer once its record's write window ended", answered)
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || answer.Code != "" {
		t.Fatalf("the takeover claim whose record nothing answered: %d (Retry-After %q, code %q) %s; want 503 with Retry-After: 1 and no code",
			recorder.Code, recorder.Header().Get("Retry-After"), answer.Code, recorder.Body.String())
	}
	if want := busUnansweredPrefix + ": " + errTakeoverUnrecorded.Error(); !strings.HasPrefix(answer.Error, want) {
		t.Fatalf("the claim's error reads %q, want it to begin %q", answer.Error, want)
	}
	t.Logf("the claim's answer: %d %s", recorder.Code, answer.Error)

	if got, err := rig.harness.registry.RoleHolder(role); err != nil || got != previous {
		t.Fatalf("role %s is held by %q (%v), want %q: the claim wrote nothing", role, got, err, previous)
	}
	records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read the takeover records of %s: %v", role, err)
	}
	if len(records) != 0 {
		t.Fatalf("the stream holds %d takeover records of %s, want none: the relay dropped the record's write", len(records), role)
	}
}

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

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
	recordClock := clocktest.New(time.Now())
	rig.deps.delivery.clock = recordClock
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postRoleClaim(rig.mux, claimant, role, "", false) }()
	recordClock.AwaitArmedAt(t, "the takeover record's write window (takeoverRecordWindow) armed on the listener's clock", recordClock.Now().Add(takeoverRecordWindow))
	recordClock.Advance(takeoverRecordWindow)
	recorder := testwait.Receive(t, "the takeover claim's answer once its record's write window ended", answered)
	requireClaimFaultAnswered(t, recorder, rig.harness.logs.String(), listenerwire.CodeRoleClaimNotWritten,
		busUnansweredPrefix+": "+errTakeoverUnrecorded.Error()+" (role "+role+")", role, previous, claimant, bus.TakeoverSubjectPrefix+role+"."+previous)
	t.Logf("the claim's answer: %d %s", recorder.Code, recorder.Body.String())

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

func requireClaimFaultAnswered(t *testing.T, recorder *httptest.ResponseRecorder, logs, code, text, role, previous, claimant, failure string) {
	t.Helper()
	if answer := requireRoleNamedAlone(t, recorder, http.StatusServiceUnavailable, text, previous, claimant); answer.Code != code {
		t.Errorf("the claim answered the code %q, want %s", answer.Code, code)
	}
	for line := range strings.Lines(logs) {
		var record struct {
			Role     string `json:"role"`
			Previous string `json:"previous_session_id"`
			Claimant string `json:"session_id"`
			Error    string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Role == role && record.Previous == previous && record.Claimant == claimant && strings.Contains(record.Error, failure) {
			return
		}
	}
	t.Errorf("no log line names role %s, the session %s it is taken from, the claimant %s and %q, so nobody can tell what failed:\n%s", role, previous, claimant, failure, logs)
}

//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFrameThatTheWaitingStoreTookIsNoLoss(t *testing.T) {
	t.Parallel()
	access := newPrivateRigWith(t, privateRigOptions{url: expiryURL(t), clock: newAheadClock()})
	access.relays.setOwned(false)
	rig := expiryRigOn(t, access.relayRig)
	token := access.namedToken(privIntruder, "INFRA")
	rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
	}
	rig.join(t, privIntruder)
	waits := rig.storeProjectMail(t, "INFRA")
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "before the store takes the frame", waits)
	stored, err := rig.harness.client.StoredMessageAt(testwait.Context(t), waits)
	if err != nil {
		t.Fatalf("read the message at %d: %v", waits, err)
	}

	createWaitingItems(t, rig.harness.client.JS())
	rig.relays.cfg.waiting = newWaitingItems(access.met, rig.harness.config.logger)
	rig.relays.cfg.waiting.keepIn(bus.NewWaitingItems(rig.harness.client))
	rig.relays.cfg.now = func() time.Time { return stored.Time.Add(waitingSessionAge) }
	acker := &countingAcker{}
	frame := bus.SessionMessage{SessionAcker: acker, Subject: stored.Subject, Data: stored.Data, StreamSeq: waits, StoredAt: stored.Time}
	if kept := rig.relays.keepFrame(testwait.Context(t), rig.sessionID, rig.streamID(t), frame); !kept || acker.acks.Load() != 1 {
		t.Fatalf("the store took the frame: %v, with %d acknowledgements, want it taken and acknowledged once", kept, acker.acks.Load())
	}
	rig.ageOut(t, waits)
	rig.requireNoLoss(t, "after the frame that waits in the store expired on the stream", expiryReturn{resume: &rig.resume})
}

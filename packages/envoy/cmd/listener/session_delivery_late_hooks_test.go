//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func noGrantFault(string) error {
	return fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, bus.ErrPublishDenied)
}

func TestARegistrationWhoseLookIsRefusedTheGrantIsRefusedWhileACreateIsUnderWay(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_look_refused")
	consumers := r.deps.consumers.consumers
	consumers.SetInfoFault(noGrantFault)
	r.refusedSubscribe(t, consumerRegistration(r.sessionID, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, refusal.NoGrant.String())
	if !consumers.CreateUnderWay(r.sessionID) {
		t.Error("the refused look settled the create, which the server can still make")
	}
	r.requireOneCreate(t)
}

func TestARelayWhoseLookIsRefusedTheGrantEndsUntilTheNextRegistration(t *testing.T) {
	t.Parallel()
	r := startUnansweredCreate(t, "ses_relay_look_refused")
	consumers := r.deps.consumers.consumers
	look := r.unsent.Add(firstCreateLook(r.sessionID))
	r.fake.AwaitArmedAt(t, "the first look for the consumer", look)
	consumers.SetInfoFault(noGrantFault)
	r.fake.Set(look)
	if !r.relays.runs.wait(testwait.Context(t)) {
		t.Fatalf("the relay of %s still looks for its consumer though NATS refuses the look", r.sessionID)
	}
	consumers.SetInfoFault(nil)
	r.awaitMade(t)
	r.grant.Advance(noGrantBackoff)
	r.subscribe(t, consumerRegistration(r.sessionID, "epoch-1"))
	requireFrames(t, r.standIn.receive(t, 1), r.item)
	r.requireOneCreate(t)
}

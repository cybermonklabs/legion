//go:build envoy_observation_test

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A hold of api-reset-request-parked that selects a Source catches only the reset requests that
// source's trace counted: another source's request passes it at once, and the owner's waits, with
// its source and subject on its events, until the hold is released.
func TestAResetHoldWithASourceCatchesOnlyThatSourcesRequests(t *testing.T) {
	t.Parallel()
	owner, other := "_INBOX_"+t.Name()+"_owner", "_INBOX_"+t.Name()+"_other"
	const subject = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ordered"
	hold, err := listenerObservation.arm(barrierAPIResetRequestParked, observationPoint{Origin: "sdk", Source: owner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listenerObservation.release(hold.ID) })
	request := func(source string) bus.APIObservation {
		return bus.APIObservation{Boundary: barrierAPIResetRequestParked, Family: "CONSUMER.DELETE", Origin: "sdk", Caller: "none", Source: source, Subject: subject, CallbackID: 1}
	}

	testwait.Returns(t, "another source's reset request to pass the owner's hold", func() { observeAPIEvent(request(other)) })
	returned := make(chan struct{})
	go func() {
		observeAPIEvent(request(owner))
		close(returned)
	}()
	var parked observationEvent
	for parked.Kind == "" {
		events, next := listenerObservation.eventsAfter(0)
		for _, event := range events {
			if event.Kind == "api-reset-request-parked" && event.Hold == hold.ID {
				parked = event
			}
		}
		if parked.Kind == "" {
			testwait.Receive(t, "the owner's reset request to park at its hold", next)
		}
	}
	if parked.Source != owner || parked.API == nil || parked.API.Source != owner || parked.API.Subject != subject {
		t.Fatalf("the parked event names point source %q and report %+v; want source %q and subject %q", parked.Source, parked.API, owner, subject)
	}
	select {
	case <-returned:
		t.Fatal("the owner's reset request went on while its hold was armed")
	default:
	}

	events, _ := listenerObservation.eventsAfter(0)
	arrived := map[string]int{}
	for _, event := range events {
		if event.API == nil || event.API.Subject != subject {
			continue
		}
		switch {
		case event.Kind == "api-reset-request-arrived":
			arrived[event.API.Source]++
		case event.Hold == hold.ID && event.API.Source != owner:
			t.Fatalf("the owner's hold caught a reset request of source %q: %+v", event.API.Source, event)
		}
	}
	if arrived[owner] != 1 || arrived[other] != 1 {
		t.Fatalf("the reset requests arrived %v by source; want one of %q and one of %q", arrived, owner, other)
	}
	if held := listenerObservation.list(); !holdsOnly(held, hold.ID, owner) {
		t.Fatalf("the holds armed hold %+v; want hold %s to hold the owner's reach alone", held, hold.ID)
	}

	if err := listenerObservation.release(hold.ID); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the owner's reset request to go on at the release", returned)
}

// holdsOnly reports whether the hold id among holds holds exactly one reach, of source.
func holdsOnly(holds []observationHold, id, source string) bool {
	for _, hold := range holds {
		if hold.ID == id {
			return len(hold.Reached) == 1 && hold.Reached[0].Source == source
		}
	}
	return false
}

//go:build !envoyharnessdrop

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

func TestAnOrdinaryListenerDiscardsNoStoredDelivery(t *testing.T) {
	t.Parallel()
	const sessionID = harnessdrop.SessionPrefix + "00000001"
	msg := bus.SessionMessage{Data: []byte("{}"), StreamSeq: 100, Delivered: 1, SessionAcker: nakAcker{}}
	if !harnessdrop.Droppable(sessionID, harnessdrop.Control(msg.Data)) {
		t.Fatal("the fault does not count this delivery, so the test shows nothing")
	}
	for range 200 {
		if faultDropAfterStorage(&sessionRelays{}, sessionID, "stream-a", msg) {
			t.Fatal("the listener discarded a stored delivery, want that of a build with the drop fault alone")
		}
	}
}

//go:build !envoyharnessdrop

package main

import (
	"io"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestAnOrdinaryListenerDiscardsNoStoredDelivery(t *testing.T) {
	t.Parallel()
	const sessionID = harnessdrop.SessionPrefix + "00000001"
	msg := bus.SessionMessage{Data: []byte("{}"), Delivered: 1, SessionAcker: nakAcker{}}
	if !harnessdrop.Droppable(sessionID, harnessdrop.Control(msg.Data)) {
		t.Fatal("the fault does not count this delivery, so the test shows nothing")
	}
	relays := &sessionRelays{logger: logging.NewWithWriter("test-machine", io.Discard)}
	for seq := range uint64(200) {
		msg.StreamSeq = seq + 1
		if faultDropAfterStorage(relays, sessionID, "stream-a", msg) {
			t.Fatalf("the listener discarded stored delivery %d, want that of a build with the drop fault alone", msg.StreamSeq)
		}
	}
}

package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// dropWhenWithheld drops every connection through hold once it has withheld the first reply held
// names (testnats.ReplyHold.Drop), and reports on the returned channel whether it did before the
// test's give-up (testwait.Context). It runs off the test's goroutine, which makes the request the
// hold withholds.
func dropWhenWithheld(t *testing.T, hold *testnats.ReplyHold, held *testnats.HeldReplies) <-chan bool {
	t.Helper()
	giveUp := testwait.Context(t)
	dropped := make(chan bool, 1)
	go func() {
		select {
		case <-held.Withheld():
			hold.Drop()
			dropped <- true
		case <-giveUp.Done():
			dropped <- false
		}
	}()
	return dropped
}

// A keep whose acknowledgement the connection's drop lost, its send a duplicate of a copy another
// send of the same dedupe key stored before it, takes that copy as a repeat, as it does where no
// drop came: its own send may have stored a copy (bus.ErrUnacknowledged, or the bus's Resent
// answer once the connection is back), but the copy the stream names carries another event id, so
// its own send was dropped as that copy's duplicate and stored nothing (storeKeptRoleCopy). The
// sender limit charges nothing for such a repeat (roleSend.kept). The hold withholds the stream's
// acknowledgement of the second keep's publish and then drops the connection, which the client
// reconnects through.
//
// The control is storeKeptRoleCopy with the event id left out of the judgement
// (held.repeat = !ownSend): the keep takes the other send's copy as its own, and its sender is
// charged for a message the lane already held.
func TestAKeepWhoseAckTheDropLostTakesAnotherSendsCopyAsARepeat(t *testing.T) {
	t.Parallel()
	client, hold := heldListenerClient(t)
	const role = "lost-keep-other-role"
	cfg := listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{}), now: time.Now}
	earlier := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "lost-keep-other-00")
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "lost-keep-other-00")
	// The keeps' own context ends five seconds before the row's waits give up, so a keep that
	// waits for it fails the row with its own answer rather than at the binary's deadline.
	own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, testwait.Margin+5*time.Second))
	defer cancel()
	stored, err := storeKeptRoleCopy(own, cfg, role, earlier, client.PublishStoredAckKeptFor, bus.Keep{})
	if err != nil || stored.repeat {
		t.Fatalf("the earlier send's keep answered %+v, %v, want a new copy", stored, err)
	}

	dropped := dropWhenWithheld(t, hold, hold.Hold(bus.KeptRoleSubject(role)))
	kept, err := storeKeptRoleCopy(own, cfg, role, item, client.PublishStoredAckKeptFor, bus.Keep{})
	if !testwait.Receive(t, "the hold to withhold the keep's acknowledgement and drop the connection", dropped) {
		t.Fatalf("the hold withheld no acknowledgement of the keep's publish, so no drop took it (keep: %+v, %v)", kept, err)
	}
	if err != nil {
		t.Fatalf("the keep whose acknowledgement the drop lost answered %v, want the earlier copy answered as a repeat", err)
	}
	if kept.item.EventID != earlier.EventID || kept.sequence != stored.sequence {
		t.Fatalf("the keep answered the copy of event %s at %d, want the earlier send's copy of event %s at %d",
			kept.item.EventID, kept.sequence, earlier.EventID, stored.sequence)
	}
	if !kept.repeat {
		t.Fatalf("the keep answered the earlier send's copy at sequence %d as its own, which the sender limit charges for", kept.sequence)
	}
}

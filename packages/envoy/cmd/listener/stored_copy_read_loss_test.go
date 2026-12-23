package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A repeat's duplicate verdict names the copy the stream already holds, which the topic publish
// route reads back (publishHeld's storedCopy, through readStoredAt and
// bus.Client.NextStoredMessage). A read whose reply the drop of the listener's connection lost
// answers that loss (bus.ErrRequestLostWithConnection), and the route answers the repeat 503 with
// Retry-After: 1 under storedCopyUnreadablePrefix, naming the loss, with no envelope, while the
// stream still holds the first publish's one copy. That answer is the recovery: the caller sends
// the repeat again under the same idempotency_key, and once the connection is back that repeat
// reads the copy and is answered it with duplicate.
//
// The hold (testnats.ReplyHold) withholds the read's reply, then cuts the connection and refuses
// its reconnects until the 503 is in, so the route answered while the connection was down. The
// route's budget runs on a fake nothing moves before the give-up (listenerDeps.clock,
// heldToTheGiveUp), so the read ends at the loss however long the box takes from the hold's
// report to the cut, never at that budget.
//
// Control: publishHeld answering a copy it could not read as the repeat's own new message, in
// place of the read's error, fails the row at "the repeat whose stored copy's read the drop lost:
// status 200".
func TestARepeatWhoseStoredCopyReadTheDropLostIsAnswered503AndTheCopyOnceBack(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client := setupPublishTestClientOn(t, hold.URL(), bus.WithPromptReconnect())
	rig := newSenderLimitRigOn(t, client, url)
	rig.deps.clock = heldToTheGiveUp(t)
	const sender = "ses_copy_read_lost"
	topic := "notifications.team.copy-read-lost-" + id.New()
	key := map[string]any{"idempotency_key": uuid.NewString()}

	first := held(t, rig.publishFrom(t, sender, topic, key))
	first.requireStatus(t, "the first publish", http.StatusOK)
	if first.Duplicate || first.envelope.EventID == "" {
		t.Fatalf("the first publish answered %s, want its envelope with no duplicate", first.raw)
	}

	withheld := hold.Hold("$JS.API.STREAM.MSG.GET." + bus.Stream)
	pending := rig.start(rig.publishRequestFrom(t, sender, topic, key))
	const reading = "the hold to withhold the reply of the repeat's read of its stored copy"
	testwait.Until(t, reading, func() (bool, bool) {
		pending.requireUnanswered(t, reading)
		select {
		case <-withheld.Withheld():
			return true, true
		default:
			return false, false
		}
	})
	hold.Cut()
	t.Cleanup(hold.Restore)
	const lostRead = "the repeat whose stored copy's read the drop lost"
	lost := held(t, pending.answer(t))
	lost.requireStatus(t, lostRead, http.StatusServiceUnavailable)
	if lost.retryAfter != "1" {
		t.Fatalf("%s answered Retry-After %q, want 1", lostRead, lost.retryAfter)
	}
	if lost.envelope.EventID != "" || lost.Duplicate {
		t.Fatalf("%s answered an envelope: %s", lostRead, lost.raw)
	}
	if !strings.HasPrefix(lost.Error, storedCopyUnreadablePrefix+": ") || !strings.Contains(lost.Error, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("%s answered the error %q, want the unread stored copy's naming the loss (%v)", lostRead, lost.Error, bus.ErrRequestLostWithConnection)
	}
	lost.requireOutcome(t, lostRead, outcomeStoredCopyUnreadable)

	hold.Restore()
	testwait.Until(t, "the listener's connection to be back", func() (bool, bool) {
		back := client.Connected()
		return back, back
	})
	kept := heldCopy(t, client, topic)
	if kept.EventID != first.envelope.EventID {
		t.Fatalf("the stream holds event %s on %s, want the first publish's %s", kept.EventID, topic, first.envelope.EventID)
	}
	held(t, rig.publishFrom(t, sender, topic, key)).requireHeld(t, "the repeat sent again once the connection is back", kept, true)
}

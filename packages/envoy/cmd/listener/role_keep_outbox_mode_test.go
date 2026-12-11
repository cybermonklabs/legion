// What a walk tells Dispatch when the role's live holder does not take the delivery mode of a copy
// Dispatch's outbox kept.

package main

import "testing"

// A copy Dispatch's outbox kept whose delivery mode the role's live holder does not take is
// dropped inside its hour and told to Dispatch, as the end of its hour tells it: one expiry notice
// on the role's expiry subject naming the event, the role, the copy's attempt, its key and its
// stream sequence, and no dead letter, so Dispatch's outbox keeps the event again or records it
// undelivered (rule 6 of judgeKeptRoleCopy). Beside it, in the same walk: a copy of Dispatch's
// delivery of a post is told to Dispatch the same way, a copy that names its sender gets a dead
// letter and no notice, a copy that names no source session gets neither, and no copy is counted
// on envoy_role_kept_expired_total, since each ended inside its hour.
func TestAnOutboxCopyALiveHolderDoesNotTakeIsToldToDispatch(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "hour-outbox-mode-told"
	unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
	before := rig.now()
	held := dropForDeliveryMode(t, rig, role, unanswered, session, outbox, delivery)
	// The walk ends the copies in lane order, each with its notice stored before its cursor moves
	// on, so the delivery copy's notice line, the last copy's, comes after the outbox copy's notice.
	rig.waitReported(role, expiryNoticeLine, 1)
	droppedBy := rig.now()
	noticesOf := func(t *testing.T, eventID string) []storedNotice {
		var found []storedNotice
		for _, n := range rig.expiryNotices(t, role) {
			if n.notice.EventID == eventID {
				found = append(found, n)
			}
		}
		return found
	}

	t.Run("changed: the outbox copy is told to Dispatch with one expiry notice and no dead letter", func(t *testing.T) {
		copied := held[2]
		notices := noticesOf(t, copied.item.EventID)
		if len(notices) != 1 {
			t.Fatalf("the stream holds %d expiry notices for the outbox copy %s, want one: %+v", len(notices), copied.item.EventID, rig.expiryNotices(t, role))
		}
		assertNoticeOf(t, notices[0], role, copied, 1, before, droppedBy)
		if lines := rig.lines(expiryNoticeLine, map[string]any{"role": role, "event_id": copied.item.EventID}); len(lines) != 1 || lines[0]["kept_by"] != expiryNoticeDispatchLabel {
			t.Fatalf("the notice lines of the outbox copy are %v, want one naming kept_by %s", lines, expiryNoticeDispatchLabel)
		}
		if letters := rig.deadLetters(t, copied.item.SourceSession, copied.item.EventID); len(letters) != 0 {
			t.Fatalf("the outbox copy's author was sent dead letters %+v, want none", letters)
		}
	})
	t.Run("preserved: the copy of Dispatch's delivery of a post is told to Dispatch with one expiry notice", func(t *testing.T) {
		if notices := noticesOf(t, held[3].item.EventID); len(notices) != 1 {
			t.Fatalf("the stream holds %d expiry notices for the delivery copy, want one", len(notices))
		}
	})
	t.Run("preserved: the copy that names its sender gets a dead letter and no notice", func(t *testing.T) {
		if notices := noticesOf(t, held[1].item.EventID); len(notices) != 0 {
			t.Fatalf("the stream holds expiry notices %+v for the copy that names its sender, want none", notices)
		}
		rig.waitDeadLetter(t, held[1])
	})
	t.Run("preserved: the copy that names no source session gets no notice and no dead letter", func(t *testing.T) {
		if notices := noticesOf(t, held[0].item.EventID); len(notices) != 0 {
			t.Fatalf("the stream holds expiry notices %+v for the copy that names no source session, want none", notices)
		}
		if letters := rig.envoyLetters(t); len(letters) != 1 || letters[0].SourceEventID != held[1].item.EventID {
			t.Fatalf("the stream holds dead letters %+v, want only the one for the copy that names its sender", letters)
		}
	})
	t.Run("preserved: no copy is counted on envoy_role_kept_expired_total", func(t *testing.T) {
		if listener, dispatchOutbox := rig.count(t, hourExpired), rig.count(t, hourExpiredOutbox); listener != 0 || dispatchOutbox != 0 {
			t.Fatalf("envoy_role_kept_expired_total counts %d listener copies and %d outbox copies, want none: each copy ended inside its hour", listener, dispatchOutbox)
		}
	})
}

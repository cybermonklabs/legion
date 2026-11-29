// How a kept role copy that ends at its hour telling no one is logged, beside the copies whose end
// tells their sender or Dispatch.

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// keptCopyOfEachKind is one copy for role of each kind a walk tells apart at the end of its hour
// (bus.ClassifyKeptCopy): one the listener kept that names no source session, whose end tells no
// one (bus.KeptCopyUnanswered), as a message published straight onto the role lane leaves; one
// that names its sender, owed a dead letter (bus.KeptCopySession); one Dispatch's outbox kept,
// owed an expiry notice (bus.KeptCopyOutbox); and one of Dispatch's delivery of a post, owed an
// expiry notice too (bus.KeptCopyDispatchDelivery).
func keptCopyOfEachKind(role string) (unanswered, session, outbox, delivery contracts.Envelope) {
	delivery = listenerCopy(role, "", "Dispatch's delivery of a post")
	delivery.Source, delivery.SourceEventID = "dispatch", bus.DispatchPostEventID(deliveredPost)
	return listenerCopy(role, "", "a message published straight onto the role lane"),
		listenerCopy(role, "ses_unaccounted_sender", "a publish that names its sender"),
		outboxCopy(role, "ses_unaccounted_outbox_author", "a Dispatch event routed to the role"),
		delivery
}

// dropAtHourEnd keeps items on role's kept lane of rig, in order, runs rig's sweeps with the clock
// past the copies' hour, and waits until the walk has passed the last copy and reported a drop line
// for each, and returns the copies the lane held. rig's sweeps must not have started.
func dropAtHourEnd(rig *hourRig, role string, items ...contracts.Envelope) []laneCopy {
	rig.t.Helper()
	held := make([]laneCopy, 0, len(items))
	for _, item := range items {
		held = append(held, rig.keep(role, item))
	}
	rig.startSweeps()
	rig.moveClock(time.Hour + time.Minute)
	rig.waitPassed(role, held[len(held)-1].sequence)
	rig.waitReported(role, hourDropLine, len(held))
	rig.letSweepsRun()
	return held
}

// A walk drops each of the four kinds of copy at the end of its hour, and logs one drop line for
// each. The copy whose end tells no one, a copy the listener kept that names no source session, is
// the one line at ERROR (keptRoleDroppedReport): it gets no dead letter and no expiry notice, so
// the line is the only sign that its message ended unread. Each of the other three is told to its
// sender or to Dispatch, and its line stays the WARN it was. Each is counted once on
// envoy_role_kept_expired_total, as before. The rows read one walk's drops of all four.
func TestAKeptCopyThatEndsTellingNoOneIsLoggedAtError(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "hour-unaccounted-level"
	unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
	held := dropAtHourEnd(rig, role, unanswered, session, outbox, delivery)
	for i, row := range []struct {
		name, level string
	}{
		{"changed: the copy that names no source session and tells no one is dropped at ERROR", "ERROR"},
		{"preserved: the copy that names its sender, who gets a dead letter, is dropped at WARN", "WARN"},
		{"preserved: the copy Dispatch's outbox kept, told to Dispatch, is dropped at WARN", "WARN"},
		{"preserved: the copy of Dispatch's delivery of a post, told to Dispatch, is dropped at WARN", "WARN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			drops := rig.lines(hourDropLine, map[string]any{"role": role, "event_id": held[i].item.EventID})
			if len(drops) != 1 || drops[0]["level"] != row.level {
				t.Fatalf("the drop lines of event %s are %v, want one at %s", held[i].item.EventID, drops, row.level)
			}
		})
	}
	t.Run("preserved: each copy is counted once on envoy_role_kept_expired_total", func(t *testing.T) {
		if listener, dispatchOutbox := rig.count(hourExpired), rig.count(hourExpiredOutbox); listener != 3 || dispatchOutbox != 1 {
			t.Fatalf("envoy_role_kept_expired_total counts %d listener copies and %d outbox copies, want 3 and 1", listener, dispatchOutbox)
		}
	})
}

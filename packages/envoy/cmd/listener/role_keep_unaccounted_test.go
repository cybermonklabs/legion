// How a kept role copy that ends telling no one is logged, beside the copies whose end tells their
// sender or Dispatch.

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

// keptCopyOfEachKind is one copy for role of each kind a walk tells apart when it ends a copy
// (bus.ClassifyKeptCopy): one the listener kept that names no source session, whose end tells no
// one (bus.KeptCopyUnanswered), as a message published straight onto the role lane leaves; one
// that names its sender, owed a dead letter (bus.KeptCopySession); one Dispatch's outbox kept
// (bus.KeptCopyOutbox); and one of Dispatch's delivery of a post, owed an expiry notice
// (bus.KeptCopyDispatchDelivery).
func keptCopyOfEachKind(role string) (unanswered, session, outbox, delivery contracts.Envelope) {
	delivery = listenerCopy(role, "", "Dispatch's delivery of a post")
	delivery.Source, delivery.SourceEventID = "dispatch", bus.DispatchPostEventID(deliveredPost)
	return listenerCopy(role, "", "a message published straight onto the role lane"),
		listenerCopy(role, "ses_unaccounted_sender", "a publish that names its sender"),
		outboxCopy(role, "ses_unaccounted_outbox_author", "a Dispatch event routed to the role"),
		delivery
}

// keepAll keeps items on role's kept lane of rig, in order, and returns the copies the lane holds.
func keepAll(rig *hourRig, role string, items ...contracts.Envelope) []laneCopy {
	rig.t.Helper()
	held := make([]laneCopy, 0, len(items))
	for _, item := range items {
		held = append(held, rig.keep(role, item))
	}
	return held
}

// dropAtHourEnd keeps items on role's kept lane of rig, runs rig's sweeps with the clock past the
// copies' hour, and waits until the walk has passed the last copy and reported a drop line for
// each, and returns the copies the lane held. rig's sweeps must not have started.
func dropAtHourEnd(rig *hourRig, role string, items ...contracts.Envelope) []laneCopy {
	rig.t.Helper()
	held := keepAll(rig, role, items...)
	rig.startSweeps()
	rig.moveClock(time.Hour + time.Minute)
	rig.waitPassed(role, held[len(held)-1].sequence)
	rig.waitReported(role, hourDropLine, len(held))
	rig.letSweepsRun()
	return held
}

// dropForDeliveryMode keeps items on role's kept lane of rig, each with the delivery mode steer,
// has a live holder that takes btw alone claim the role, and waits until the walk for that holder
// has passed the last copy and reported a delivery mode line for each, inside the copies' hour,
// and returns the copies the lane held. rig's sweeps must not have started.
func dropForDeliveryMode(rig *hourRig, role string, items ...contracts.Envelope) []laneCopy {
	rig.t.Helper()
	for i := range items {
		items[i].Payload = `{"delivery":{"mode":"steer"}}`
	}
	held := keepAll(rig, role, items...)
	rig.startSweeps()
	rig.claim(rig.listeners[1], "ses_unaccounted_mode_holder", role,
		session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
	rig.waitPassed(role, held[len(held)-1].sequence)
	rig.waitReported(role, hourModeLine, len(held))
	rig.letSweepsRun()
	return held
}

// requireLevels fails the test unless the lines named line of role on rig hold one line at each
// level levels gives for the copy held at the same place, each its own subtest under names.
func requireLevels(t *testing.T, rig *hourRig, line, role string, held []laneCopy, names, levels []string) {
	t.Helper()
	for i := range held {
		t.Run(names[i], func(t *testing.T) {
			lines := rig.lines(line, map[string]any{"role": role, "event_id": held[i].item.EventID})
			if len(lines) != 1 || lines[0]["level"] != levels[i] {
				t.Fatalf("the lines %q of event %s are %v, want one at %s", line, held[i].item.EventID, lines, levels[i])
			}
		})
	}
}

// A walk ends each of the four kinds of copy, at the end of its hour or inside it for a delivery
// mode the role's live holder does not take, and logs one line for each. The copy whose end tells
// no one, a copy the listener kept that names no source session, is the one line at ERROR, at
// either end (keptCopyUntold): it gets no dead letter and no expiry notice, so the line is the
// only sign that its message ended unread. Each of the other three keeps its WARN line, and at the
// hour each copy is counted once on envoy_role_kept_expired_total. A copy under a walk's forward
// claim, whose forward may have reached the holder, names forward_unconfirmed on its ERROR line.
func TestAKeptCopyThatEndsTellingNoOneIsLoggedAtError(t *testing.T) {
	t.Parallel()
	names := func(end string) []string {
		return []string{
			"changed: the copy that names no source session and tells no one is logged at ERROR " + end,
			"preserved: the copy that names its sender, who gets a dead letter, is logged at WARN " + end,
			"preserved: the copy Dispatch's outbox kept is logged at WARN " + end,
			"preserved: the copy of Dispatch's delivery of a post, told to Dispatch, is logged at WARN " + end,
		}
	}
	levels := []string{"ERROR", "WARN", "WARN", "WARN"}
	t.Run("at the end of the hour", func(t *testing.T) {
		t.Parallel()
		rig := newHourRig(t)
		const role = "hour-unaccounted-level"
		unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
		held := dropAtHourEnd(rig, role, unanswered, session, outbox, delivery)
		requireLevels(t, rig, hourDropLine, role, held, names("when its hour ends"), levels)
		t.Run("preserved: each copy is counted once on envoy_role_kept_expired_total", func(t *testing.T) {
			if listener, dispatchOutbox := rig.count(hourExpired), rig.count(hourExpiredOutbox); listener != 3 || dispatchOutbox != 1 {
				t.Fatalf("envoy_role_kept_expired_total counts %d listener copies and %d outbox copies, want 3 and 1", listener, dispatchOutbox)
			}
		})
	})
	t.Run("for a delivery mode the live holder does not take", func(t *testing.T) {
		t.Parallel()
		rig := newHourRig(t)
		const role = "hour-unaccounted-mode-level"
		unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
		held := dropForDeliveryMode(rig, role, unanswered, session, outbox, delivery)
		requireLevels(t, rig, hourModeLine, role, held, names("when its delivery mode is refused"), levels)
	})
	t.Run("changed: a copy whose forward may have reached the holder names forward_unconfirmed on its ERROR line", func(t *testing.T) {
		t.Parallel()
		rig := newHourRig(t)
		const role = "hour-unaccounted-forwarded"
		unanswered, _, _, _ := keptCopyOfEachKind(role)
		held := rig.keep(role, unanswered)
		rig.writeForwardClaim(role, held.sequence)
		rig.moveClock(time.Hour + time.Minute)
		rig.startSweeps()
		rig.waitPassed(role, held.sequence)
		rig.waitReported(role, hourDropLine, 1)
		rig.letSweepsRun()
		drops := rig.lines(hourDropLine, map[string]any{"role": role, "event_id": held.item.EventID})
		if len(drops) != 1 || drops[0]["level"] != "ERROR" || drops[0]["forward_unconfirmed"] != true {
			t.Fatalf("the drop lines of event %s are %v, want one at ERROR naming forward_unconfirmed true", held.item.EventID, drops)
		}
	})
}

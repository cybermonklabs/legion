// How many kept role copies ended telling no one: envoy_role_kept_expired_unaccounted_total.

package main

import "testing"

// hourExpiredUnaccounted is the harness's name for the listener's
// envoy_role_kept_expired_unaccounted_total (unaccountedRig).
const hourExpiredUnaccounted = "test_role_kept_expired_unaccounted"

// unaccountedRig is an hourRig whose listeners count the copies that end telling no one on
// hourExpiredUnaccounted, as main.go registers envoy_role_kept_expired_unaccounted_total.
func unaccountedRig(t *testing.T) *hourRig {
	t.Helper()
	rig := newHourRig(t)
	for _, l := range rig.listeners {
		l.cfg.roleKeptExpiredUnaccounted = l.harness.metrics.NewCounter(hourExpiredUnaccounted, "test")
		l.rewire(t)
	}
	return rig
}

// The counter counts one for each kept copy whose end tells no one, a copy the listener kept that
// names no source session, whether the walk drops it at the end of its hour or inside it for a
// delivery mode the role's live holder does not take, and nothing for a copy whose end its sender
// or Dispatch is told of, or an outbox copy. Each row ends its copies on a rig of its own, since
// the counter has no label to tell lanes apart. A no-increment row passes for a counter that never
// counts, so the +1 rows are the ones a listener that ends the copy without counting it fails.
func TestAKeptCopyThatEndsTellingNoOneIsCounted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// line is the line of the end: the drop line at the hour, or the delivery mode line.
		line string
		drop func(t *testing.T, rig *hourRig, role string, untold bool) []laneCopy
	}{
		{"at the end of the hour", hourDropLine, func(t *testing.T, rig *hourRig, role string, untold bool) []laneCopy {
			unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
			if untold {
				return dropAtHourEnd(t, rig, role, unanswered)
			}
			return dropAtHourEnd(t, rig, role, session, outbox, delivery)
		}},
		{"for a delivery mode the live holder does not take", hourModeLine, func(t *testing.T, rig *hourRig, role string, untold bool) []laneCopy {
			unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
			if untold {
				return dropForDeliveryMode(t, rig, role, unanswered)
			}
			return dropForDeliveryMode(t, rig, role, session, outbox, delivery)
		}},
	} {
		t.Run("+1: a copy that names no source session is counted once, beside its ERROR line, "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := unaccountedRig(t)
			const role = "hour-unaccounted-counted"
			held := row.drop(t, rig, role, true)
			if got := rig.count(t, hourExpiredUnaccounted); got != 1 {
				t.Fatalf("envoy_role_kept_expired_unaccounted_total is %d, want 1", got)
			}
			if lines := rig.lines(row.line, map[string]any{"role": role, "level": "ERROR"}); len(lines) != 1 || lines[0]["event_id"] != held[0].item.EventID {
				t.Fatalf("the ERROR lines %q are %v, want one naming event %s", row.line, lines, held[0].item.EventID)
			}
		})
		t.Run("no increment: a copy that names its sender, an outbox copy and a copy of Dispatch's delivery of a post are not counted, "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := unaccountedRig(t)
			const role = "hour-unaccounted-told"
			row.drop(t, rig, role, false)
			if got := rig.count(t, hourExpiredUnaccounted); got != 0 {
				t.Fatalf("envoy_role_kept_expired_unaccounted_total is %d, want 0: no copy's end tells no one", got)
			}
			if lines := rig.lines(row.line, map[string]any{"role": role, "level": "ERROR"}); len(lines) != 0 {
				t.Fatalf("the ERROR lines %q are %v, want none", row.line, lines)
			}
		})
	}
}

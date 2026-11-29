// How many kept role copies ended at their hour telling no one: envoy_role_kept_expired_unaccounted_total.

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

// The counter counts one copy for each kept copy whose end tells no one, a copy the listener kept
// that names no source session, and nothing for a copy whose end its sender or Dispatch is told
// of. Each row drops its copies on a rig of its own, since the counter has no label to tell lanes
// apart. The no-increment row passes for a counter that never counts, so the +1 row is the one a
// listener that drops the copy without counting it fails.
func TestAKeptCopyThatEndsTellingNoOneIsCounted(t *testing.T) {
	t.Parallel()
	t.Run("+1: a copy that names no source session is counted once, beside its ERROR line", func(t *testing.T) {
		t.Parallel()
		rig := unaccountedRig(t)
		const role = "hour-unaccounted-counted"
		unanswered, _, _, _ := keptCopyOfEachKind(role)
		held := dropAtHourEnd(rig, role, unanswered)
		if got := rig.count(hourExpiredUnaccounted); got != 1 {
			t.Fatalf("envoy_role_kept_expired_unaccounted_total is %d, want 1", got)
		}
		if lines := rig.lines(hourDropLine, map[string]any{"role": role, "level": "ERROR"}); len(lines) != 1 || lines[0]["event_id"] != held[0].item.EventID {
			t.Fatalf("the ERROR drop lines are %v, want one naming event %s", lines, held[0].item.EventID)
		}
	})
	t.Run("no increment: a copy that names its sender, an outbox copy and a copy of Dispatch's delivery of a post are not counted", func(t *testing.T) {
		t.Parallel()
		rig := unaccountedRig(t)
		const role = "hour-unaccounted-told"
		_, session, outbox, delivery := keptCopyOfEachKind(role)
		dropAtHourEnd(rig, role, session, outbox, delivery)
		if got := rig.count(hourExpiredUnaccounted); got != 0 {
			t.Fatalf("envoy_role_kept_expired_unaccounted_total is %d, want 0: each copy's end was told to its sender or to Dispatch", got)
		}
		if lines := rig.lines(hourDropLine, map[string]any{"role": role, "level": "ERROR"}); len(lines) != 0 {
			t.Fatalf("the ERROR drop lines are %v, want none", lines)
		}
	})
}

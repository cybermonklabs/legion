package main

import "testing"

const hourExpiredUnaccounted = "test_role_kept_expired_unaccounted"

const hourUntoldExpired = hourExpiredUnaccounted + `{reason="expired",kind="no_sender"}`

func unaccountedRig(t *testing.T) *hourRig {
	t.Helper()
	rig := newHourRig(t)
	for _, l := range rig.listeners {
		l.cfg.roleKeptExpiredUnaccounted = l.harness.metrics.NewCounter(hourExpiredUnaccounted, "test")
		l.rewire(t)
	}
	return rig
}

func TestAKeptCopyThatEndsTellingNoOneIsCounted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		line   string
		series string
		drop   func(rig *hourRig, role string, untold bool) []laneCopy
	}{
		{"at the end of the hour", hourDropLine, hourUntoldExpired, func(rig *hourRig, role string, untold bool) []laneCopy {
			unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
			if untold {
				return dropAtHourEnd(rig, role, unanswered)
			}
			return dropAtHourEnd(rig, role, session, outbox, delivery)
		}},
		{"for a delivery mode the live holder does not take", hourModeLine, hourExpiredUnaccounted + `{reason="delivery_mode",kind="no_sender"}`, func(rig *hourRig, role string, untold bool) []laneCopy {
			unanswered, session, outbox, delivery := keptCopyOfEachKind(role)
			if untold {
				return dropForDeliveryMode(rig, role, unanswered)
			}
			return dropForDeliveryMode(rig, role, session, outbox, delivery)
		}},
	} {
		t.Run("+1: a copy that names no source session is counted once, beside its ERROR line, "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := unaccountedRig(t)
			const role = "hour-unaccounted-counted"
			held := row.drop(rig, role, true)
			if got := rig.count(row.series); got != 1 {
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
			row.drop(rig, role, false)
			if got := rig.count(row.series); got != 0 {
				t.Fatalf("envoy_role_kept_expired_unaccounted_total is %d, want 0: no copy's end tells no one", got)
			}
			if lines := rig.lines(row.line, map[string]any{"role": role, "level": "ERROR"}); len(lines) != 0 {
				t.Fatalf("the ERROR lines %q are %v, want none", row.line, lines)
			}
		})
	}
}

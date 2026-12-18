package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// TestATakeoverCopyEndsOneWindowAfterItsMessageWasFirstKept: a takeover's copy of a frame - a
// role message its holder did not read before another session took the role - keeps the time its
// message was first kept, which the frame's kept_at names for a forward from a kept lane, and its
// keep window counts from that time, not from the copy's own store time. So a message that moves
// from holder to holder ends, with its dead letter, one window after its publish, and a Legion
// daemon's notice core, which waits Envoy's keep plus its longest lag from the publish, hears of it
// within that bound. Each row copies a frame first kept long enough ago that its hour ends before
// the walk, or does not; the walk runs a quarter of an hour after the copies were stored. The
// control is the frame first kept 30 minutes before, whose hour has not ended: its copy stays.
func TestATakeoverCopyEndsOneWindowAfterItsMessageWasFirstKept(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "takeover-window"
	cfg := rig.listeners[0].cfg
	now := time.Now()
	type row struct {
		sender  string
		keptAgo time.Duration
		ended   bool
	}
	rows := []row{
		{"ses_takeover_window_old", 50 * time.Minute, true},
		{"ses_takeover_window_young", 30 * time.Minute, false},
	}
	events := make([]string, len(rows))
	keptAt := make([]time.Time, len(rows))
	sequences := make([]uint64, len(rows))
	for i, r := range rows {
		frame := listenerCopy(role, r.sender, "a frame a walk forwarded, its message first kept "+r.keptAgo.String()+" before")
		keptAt[i] = now.Add(-r.keptAgo)
		millis := keptAt[i].UnixMilli()
		frame.KeptAt = &millis
		ack, err := keepTakenRoleFrame(rig.ctx, cfg, role, frame, uint64(i+1), bus.Keep{})
		if err != nil {
			t.Fatalf("copy the frame of %s to role %s's kept lane: %v", r.sender, role, err)
		}
		events[i], sequences[i] = frame.EventID, ack.Sequence
	}
	rig.holdClock(now.Add(15 * time.Minute))
	rig.sweep()
	for i, r := range rows {
		letters := rig.deadLetters(r.sender, events[i])
		if !r.ended {
			if len(letters) != 0 {
				t.Errorf("the copy first kept %s before was dead-lettered %+v a quarter of an hour after its copy, want it kept: its hour has not ended", r.keptAgo, letters)
			}
			if cursor := rig.cursor(role); cursor.Kept >= sequences[i] {
				t.Errorf("role %s's cursor is at %d, at or past %d, the copy first kept %s before, want that copy still kept: its hour has not ended", role, cursor.Kept, sequences[i], r.keptAgo)
			}
			continue
		}
		if len(letters) != 1 {
			t.Fatalf("the copy first kept %s before has %d dead letters a quarter of an hour after its copy, want one: its hour ended %s before the walk", r.keptAgo, len(letters), 5*time.Minute)
		}
		if want := keptAt[i].UTC().Format(time.RFC3339); !strings.Contains(letters[0].Payload, "Envoy kept the message at "+want) {
			t.Fatalf("the dead letter says %q, want it to name the time the message was first kept, %s", letters[0].Payload, want)
		}
	}
}

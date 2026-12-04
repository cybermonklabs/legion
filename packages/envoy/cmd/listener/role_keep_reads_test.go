package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A kept copy that carries an expects_reply word this build does not know is one the kept lane's
// walk keeps for the role's next holder, since the walk reads a copy field by field
// (judgeKeptRoleCopy, readRoleFrame). The two other readers of a kept copy read it the same way: the
// keep that met the copy as a duplicate finds it held (heldKeptRoleCopy), rather than storing one
// more copy after it, and the sweep's wake scan counts it as a copy that wakes the role
// (keptLaneWakesItsRole).
func TestAKeptCopyWithAnExpectsReplyWordThisBuildDoesNotKnowIsReadAlikeByTheWalkTheKeepAndTheWakeScan(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "kept-unknown-expects-reply"
	var frame markedFrame
	for _, shape := range roleFramesOfEveryShape(t, role) {
		if shape.shape == "a newer build's expects_reply word" {
			frame = shape
		}
	}
	if frame.data == nil {
		t.Fatal("roleFramesOfEveryShape holds no frame with an expects_reply word this build does not know")
	}
	// The test's reads, and the code's reads it hands this context, are bounded by the shared
	// wait alone.
	ctx := testwait.Context(t)
	ack, err := harness.client.JS().Publish(bus.KeptRoleSubject(role), frame.data, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("store the copy on role %s's kept lane: %v", role, err)
	}
	stored, err := harness.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), ack.Sequence)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("read the copy back at sequence %d: %v (read sequence %d)", ack.Sequence, err, stored.Sequence)
	}

	walk := judgeKeptRoleCopy(listenerDeliveryHandlerConfig{}, role, "", session.SessionEntry{}, stored,
		keptCopyClaimOf(bus.KeptRoleCursor{}, stored.Sequence), time.Now, func(string, string) bool { return false })
	if walk.step != keptCopyWait {
		t.Errorf("the walk with no holder judges the copy as step %d, want %d: it waits for the role's next holder", walk.step, keptCopyWait)
	}
	kept, held, err := heldKeptRoleCopy(ctx, harness.config, role, ack.Sequence)
	if err != nil {
		t.Fatalf("judge the copy a duplicate keep met: %v", err)
	}
	if !held {
		t.Errorf("the keep judges the copy at sequence %d ended, want it held: the walk keeps it for the next holder", ack.Sequence)
	} else if kept.sequence != ack.Sequence {
		t.Errorf("the keep holds the copy at sequence %d, want %d", kept.sequence, ack.Sequence)
	}
	wakes, err := keptLaneWakesItsRole(ctx, harness.client, role, ack.Sequence, time.Now(), roleKeepScanMax)
	if err != nil {
		t.Fatalf("scan role %s's kept lane: %v", role, err)
	}
	if !wakes {
		t.Errorf("the wake scan does not count the copy, want it to wake role %s: the walk keeps it for the next holder", role)
	}
}

func TestWakeScanContinuesPastARecoveryCopyAtItsDeadline(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "kept-recovery-wake"
	ctx := testwait.Context(t)
	expired := listenerCopy(role, "ses_recovery_sender", "copy at its recovery deadline")
	first, err := harness.client.PublishRecoveryCopy(ctx, bus.KeptRoleSubject(role), expired,
		bus.KeptMsgID(expired.DedupeKey, role), time.Now().Add(-time.Nanosecond))
	if err != nil {
		t.Fatalf("store the expired recovery copy: %v", err)
	}
	live := listenerCopy(role, "ses_recovery_sender", "copy behind an expired recovery copy")
	if _, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), live, bus.KeptMsgID(live.DedupeKey, role)); err != nil {
		t.Fatalf("store the live copy behind the expired recovery copy: %v", err)
	}
	wakes, err := keptLaneWakesItsRole(ctx, harness.client, role, first.Sequence, time.Now(), roleKeepScanMax)
	if err != nil {
		t.Fatalf("scan role %s: %v", role, err)
	}
	if !wakes {
		t.Fatalf("the wake scan stopped at the expired recovery copy; want it to reach the live copy behind it")
	}
}

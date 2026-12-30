package main

import (
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
func TestUnplaceableRetryWindowFitsTheBoundsItDependsOn(t *testing.T) {
	t.Parallel()
	if unplaceableDeferralCap*2 >= consumerMaxAckPending {
		t.Fatalf("a cap of %d messages held back at once against the durable's MaxAckPending of %d leaves most of the pending budget to the wait: enough messages to sessions with no record would hold every slot at once and stall this machine's durable for every topic",
			unplaceableDeferralCap, consumerMaxAckPending)
	}
	settleCap := productionReceiveConfig().settleCap
	for _, window := range []time.Duration{0, 2 * time.Second, defaultUnplaceableRetryWindow, 10 * time.Minute} {
		if pending, expiry := window+consumerAckWait+settleCap, unplaceableDeferralExpiry(window); expiry <= pending {
			t.Fatalf("at a %s window a slot expires after %s, no later than the %s a waiting message can stay pending (its %s NAK delay, the durable's %s AckWait and the %s settle hold): a slot would be reclaimed while its message is still held, and the cap would stop bounding the durable's pending messages",
				window, expiry, pending, window, consumerAckWait, settleCap)
		}
	}
	if pending, expiry := consumerCopyHold+listenerConsumerAckWait(), unplaceableDeferralExpiry(0); expiry <= pending {
		t.Fatalf("a copy held %s for its session's consumer can stay pending %s, past the %s a slot and its mark last at a zero window: the copy's next delivery would find no mark and hold it again rather than decide it",
			consumerCopyHold, pending, expiry)
	}
	if ackWait := listenerConsumerAckWait(); ackWait <= relayReceiptWait {
		t.Fatalf("the durable's AckWait of %s is not above the relay's %s receipt wait: a copy whose hold NAK was lost would be decided before a session that took its first frame had acknowledged it, and that session woken",
			ackWait, relayReceiptWait)
	}
	if slow := relayReceiptWait + relayPauseFirst + relayReceiptWait; consumerCopyHold < slow {
		t.Fatalf("a copy is held %s for its session's consumer, under the %s a live session that missed one frame takes to acknowledge it (a %s receipt wait, the relay's %s pause, and the receipt wait of the frame it sends again): a live session would have its wake reported at every message",
			consumerCopyHold, slow, relayReceiptWait, relayPauseFirst)
	}
}

func TestAnOrphanedDeferralSlotIsReclaimedAtItsExpiry(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_800_000_000, 0)
	clock := start
	set := newUnplaceableDeferrals(defaultUnplaceableRetryWindow)
	set.now = func() time.Time { return clock }
	expiry := unplaceableDeferralExpiry(defaultUnplaceableRetryWindow)
	for seq := uint64(1); seq <= unplaceableDeferralCap; seq++ {
		if !set.take(seq) {
			t.Fatalf("taking orphan slot %d of %d was refused", seq, unplaceableDeferralCap)
		}
	}
	fresh := uint64(unplaceableDeferralCap + 1)
	if set.take(fresh) {
		t.Fatalf("a new message took a slot from a set holding the cap of %d - the cap no longer bounds the held-back messages", unplaceableDeferralCap)
	}

	clock = start.Add(expiry - time.Nanosecond)
	if set.take(fresh) {
		t.Fatalf("a new message took a slot %s after the orphans were taken, one nanosecond before their %s expiry - a slot was reclaimed while its message could still come back",
			clock.Sub(start), expiry)
	}
	if got := set.size(); got != unplaceableDeferralCap {
		t.Fatalf("the set holds %d slots one nanosecond before the orphans' expiry, want all %d of them", got, unplaceableDeferralCap)
	}

	clock = start.Add(expiry)
	if !set.take(fresh) {
		t.Fatalf("a new message was refused a slot at the orphans' %s expiry - %d slots whose messages never came back still hold the set full, and no message waits until a restart",
			expiry, unplaceableDeferralCap)
	}
	if got := set.size(); got != 1 {
		t.Fatalf("the set holds %d slots after the orphans expired and one new message was taken, want only that message's", got)
	}

	retaken := start.Add(expiry)
	if !set.take(1) {
		t.Fatal("an expired orphan's own sequence was refused a slot in a set holding one entry")
	}
	clock = retaken.Add(expiry - time.Nanosecond)
	if got := set.size(); got != 2 {
		t.Fatalf("the set holds %d slots one nanosecond before the re-taken sequence's fresh expiry, want 2 - the new message's and the re-taken one's", got)
	}
	clock = retaken.Add(expiry)
	if got := set.size(); got != 0 {
		t.Fatalf("the set holds %d slots at the fresh expiry of both, want none", got)
	}

	first := clock
	if !set.firstUnread(7) {
		t.Fatal("the first unanswered read of a message was not the first")
	}
	clock = first.Add(expiry - time.Nanosecond)
	if set.firstUnread(7) {
		t.Fatal("a second unanswered read of the same message, inside the expiry, was taken as the first: the line would be logged again")
	}
	last := first.Add(expiry)
	clock = last
	if set.firstUnread(7) {
		t.Fatal("an unanswered read past the first read's expiry was taken as the first: the second read did not count the expiry again from its own time")
	}
	clock = last.Add(expiry)
	if !set.firstUnread(7) {
		t.Fatal("an unanswered read of a message whose mark expired was not taken as a first one")
	}
}

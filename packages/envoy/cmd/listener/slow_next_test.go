//go:build testhooks

package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestSlowTheNextMessagesWhileAnAcknowledgementIsHeld(t *testing.T) {
	t.Parallel()
	rig := newToldRig(t, answerSettings{answer: answerDone})
	rig.failWrites(math.MaxInt64)
	held := rig.store(t, rig.inbox())
	requireSequences(t, rig.standIn.collect(t, 1, answerSoon), held)
	rig.awaitFailed(t, 1)
	answered := time.Now()
	var longest time.Duration
	for range 200 {
		stored := time.Now()
		seq := rig.store(t, rig.inbox())
		requireSequences(t, rig.standIn.collect(t, 1, answerSoon), seq)
		longest = max(longest, time.Since(stored))
	}
	info := rig.consumer(t)
	t.Logf("NEXT 200 messages, each a frame within %s of its store, all in %s; %d unacknowledged above floor %d, the held message is %d",
		longest, time.Since(answered), info.NumAckPending, info.AckFloor.Stream, held)
	if info.AckFloor.Stream >= held {
		t.Fatalf("UNKNOWN: the message at %d is acknowledged already", held)
	}
	if !strings.Contains(rig.harness.logs.String(), heldAnswerLine) {
		t.Fatalf("UNKNOWN: no line says that the acknowledgement is held")
	}
	rig.takeWrites()
	rig.awaitAnsweredByTheListener(t, held)
	t.Logf("NEXT the message at %d was acknowledged %s after its answer", held, time.Since(answered))
}

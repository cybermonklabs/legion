package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A listener's take-over is meant to end within 10 seconds (listenerTakeoverWindow), so a sender
// that made its first try as one began has to try again soon after it ends: for every end up to
// 9.75 s after the first try, the sender's first try at or after that end is planned within 10 s of
// the first. The tries are read on a fake clock (triesOnAFakeClock), so each try stands at the
// moment the schedule planned it (takeoverRetry.again), whatever a try would cost on a machine. An
// end in the last quarter second before 10 s meets the try planned at 11.75 s, inside the
// 12-second window; this test leaves that band out.
func TestEveryTakeOverEndUpTo9750msAfterTheFirstTryMeetsATryPlannedWithin10s(t *testing.T) {
	t.Parallel()
	const lastEnd, within = 9750 * time.Millisecond, 10 * time.Second
	tries := triesOnAFakeClock(t)
	for end := time.Duration(0); end <= lastEnd; end += time.Millisecond {
		next, _ := slices.BinarySearch(tries, end)
		if next == len(tries) {
			t.Fatalf("a take-over that ended %v after the first try meets no later try: the sender tried at %v", end, tries)
		}
		if tries[next] > within {
			t.Fatalf("a take-over that ended %v after the first try meets the try planned %v after it, past %v: the sender tried at %v",
				end, tries[next], within, tries)
		}
	}
}

// TakeoverTryOffsets, the schedule a test outside this package maps a sender's tries through, is
// the one the senders' loop keeps: the tries a sender makes on a fake clock.
func TestTakeoverTryOffsetsAreTheTriesTheSendersLoopPlans(t *testing.T) {
	t.Parallel()
	if tries, offsets := triesOnAFakeClock(t), TakeoverTryOffsets(); !slices.Equal(offsets, tries) {
		t.Fatalf("TakeoverTryOffsets reads %v; the senders' loop tried at %v", offsets, tries)
	}
}

// triesOnAFakeClock is when a sender whose every try meets a take-over tries, from its first try
// until its window closes, read on a fake clock that moves to each wait as the sender arms it.
func triesOnAFakeClock(t *testing.T) []time.Duration {
	t.Helper()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	fake.MoveAtEachArm(t)
	takeover := (&server{deps: Deps{Clock: fake}}).newTakeoverRetry()
	var tries []time.Duration
	if err := takeover.retry(context.Background(), func() string {
		tries = append(tries, fake.Now().Sub(takeover.first))
		return listenerUnreachablePrefix + "service starting"
	}, nil); err != nil {
		t.Fatalf("a sender with nothing to renew ended its tries with %v", err)
	}
	return tries
}

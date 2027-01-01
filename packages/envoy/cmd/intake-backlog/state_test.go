package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var epoch = time.Date(2026, 1, 1, 4, 40, 0, 0, time.UTC)

func event(id string, at time.Time, op operation) countEvent {
	return countEvent{Lane: other, journalEntry: journalEntry{At: at.UnixNano(), ID: identity(id), Op: op}}
}

func starts(n int, at time.Time) []countEvent {
	var out []countEvent
	for i := range n {
		out = append(out, event(fmt.Sprintf("start-%d", i), at, storeStarted))
	}
	return out
}

func applyAt(t *testing.T, state *checkpoint, now time.Time, events ...countEvent) {
	t.Helper()
	if _, err := state.apply(now, events); err != nil {
		t.Fatal(err)
	}
}

func fixture(count int64, at time.Time, published, acknowledged *int64) nativeSample {
	return nativeSample{
		gauge:        map[time.Time]int64{at: count},
		published:    nativePoint(at, published),
		acknowledged: nativePoint(at, acknowledged),
	}
}

func nativePoint(at time.Time, count *int64) map[time.Time]int64 {
	if count == nil {
		return nil
	}
	return map[time.Time]int64{at: *count}
}

func wantState(t *testing.T, c *checkpoint, now time.Time, wantCount int64, wantState, wantMeasurement string) {
	t.Helper()
	got := c.evaluate(other, now, countCoverage{})
	if got.Count != wantCount || got.State != wantState || got.Measurement != wantMeasurement {
		t.Fatalf("other reading = %+v, want count=%d state=%s measurement=%s", got, wantCount, wantState, wantMeasurement)
	}
}

func wantOpenWithReconciledCount(t *testing.T, c *checkpoint, now time.Time, count int64) {
	t.Helper()
	wantState(t, c, now, count, "open", "unreconciled")
	l := c.Lanes[other]
	if !l.NativeOK || l.BlindThrough != 0 || l.NativeCount != count || l.NativeAt != l.VerifiedAt {
		t.Fatalf("native point did not reconcile %d other deliveries: native count %d at %d, verified at %d, native OK %t, blind through %d",
			count, l.NativeCount, l.NativeAt, l.VerifiedAt, l.NativeOK, l.BlindThrough)
	}
}

func relayedEvent(id string, at time.Time, event countEvent) delivery {
	return delivery{ackID: id, batch: &countBatch{observed: at, members: []countMember{{event: &event, published: at}}}}
}

func TestStartBeforePublishOpensWithoutMoreTraffic(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	wantState(t, &state, start, 21, "closed", "unreconciled")
	wantState(t, &state, start.Add(4*time.Minute+59*time.Second), 21, "closed", "unreconciled")
	wantState(t, &state, start.Add(6*time.Minute), 21, "open", "unreconciled")
	if got := state.evaluate(ci, start.Add(6*time.Minute), countCoverage{}); got.State != "closed" || got.Count != 0 {
		t.Fatalf("CI reading = %+v after only other-lane counts", got)
	}
}

func TestEachPhysicalPublishAttemptCountsEvenAfterAmbiguousSuccess(t *testing.T) {
	at := epoch.Add(10 * time.Second)
	confirmed := at.Add(time.Second)
	now := at.Add(6 * time.Minute)
	acks := []countEvent{
		event("first-copy-ack", confirmed, acknowledged),
		event("second-copy-ack", confirmed, acknowledged),
	}
	correct, control := newCheckpoint(epoch), newCheckpoint(epoch)
	applyAt(t, &correct, confirmed, starts(22, at)...)
	applyAt(t, &correct, confirmed, event("distinct-physical-retry", confirmed, storeStarted))
	applyAt(t, &correct, confirmed, acks...)
	wantState(t, &correct, now, 21, "open", "unreconciled")

	applyAt(t, &control, confirmed, starts(22, at)...)
	applyAt(t, &control, confirmed, acks...)
	wantState(t, &control, now, 20, "closed", "unreconciled")
}

func TestBackdatedFailureDoesNotInventADip(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	firstFailure := epoch.Add(10 * time.Second)
	secondFailure := epoch.Add(11 * time.Second)
	applyAt(t, &state, epoch.Add(time.Minute),
		event("failed-before-start", firstFailure, notStored),
		event("failed-after-start", secondFailure, storeStarted))
	applyAt(t, &state, epoch.Add(2*time.Minute),
		event("late-start", firstFailure, storeStarted),
		event("late-correction", secondFailure, notStored))
	wantState(t, &state, epoch.Add(6*time.Minute), 21, "open", "unreconciled")
}

func TestSignedCountSurvivesADecreaseBeforeAStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, event("ack", start, acknowledged))
	wantState(t, &state, start, 0, "closed", "unreconciled")
	applyAt(t, &state, start, event("start", start, storeStarted))
	wantState(t, &state, start, 0, "closed", "unreconciled")
}

func TestStaleNativeZeroAndMissingActivityCannotClose(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(24, start)...)
	applyAt(t, &state, start.Add(time.Second), event("ack-1", start.Add(time.Second), acknowledged), event("ack-2", start.Add(time.Second), acknowledged))
	now := epoch.Add(9 * time.Minute)
	wantState(t, &state, now, 22, "open", "unreconciled")
	at := epoch.Add(time.Minute)
	state.reconcile(other, now, fixture(0, at, new(int64(24)), new(int64(2))))
	wantState(t, &state, now, 22, "open", "unreconciled")
	state.reconcile(other, now, fixture(0, at, nil, new(int64(2))))
	wantState(t, &state, now, 22, "open", "unreconciled")
	state.reconcile(other, now, fixture(22, at, new(int64(24)), new(int64(2))))
	wantState(t, &state, now, 22, "open", "current")
}

func TestBoundaryCrossingRetainsTheStartedPublish(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(55 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	first := epoch.Add(time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(0, first, new(int64(0)), new(int64(0))))
	wantState(t, &state, now, 21, "open", "unreconciled")
	second := first.Add(time.Minute)
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{first: 0, second: 21},
		published:    map[time.Time]int64{first: 0, second: 21},
		acknowledged: map[time.Time]int64{first: 0, second: 0},
	})
	wantState(t, &state, now, 21, "open", "current")
}

func TestVerifiedSampleKeepsAStartedPublishThatFinishesAfterTheCut(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(49 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	cut := epoch.Add(time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(0, cut, new(int64(0)), new(int64(0))))
	got := state.evaluate(other, now, countCoverage{})
	if got.Count != 21 || got.State != "open" {
		t.Fatalf("reading with 21 starts and a pre-publication native sample = %+v", got)
	}
}

func TestNativeCutDoesNotDoubleSubtractAConfirmation(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(22, start)...)
	cut := epoch.Add(time.Minute)
	now := epoch.Add(7 * time.Minute)
	first := fixture(21, cut, new(int64(22)), new(int64(1)))
	state.reconcile(other, now, first)
	wantState(t, &state, now, 22, "open", "unreconciled")

	logged := cut.Add(time.Second)
	applyAt(t, &state, now, event("confirmed-after-cut", logged, acknowledged))
	state.reconcile(other, now, first)
	wantState(t, &state, now, 21, "open", "unreconciled")

	next := cut.Add(time.Minute)
	first.gauge[next], first.published[next], first.acknowledged[next] = 21, 0, 0
	state.reconcile(other, now, first)
	wantState(t, &state, now, 21, "open", "current")
}

func TestDefiniteNoStoreCorrectionResolvesTheAmbiguousStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(8 * time.Minute)
	wantState(t, &state, now, 21, "open", "unreconciled")
	state.reconcile(other, now, fixture(20, epoch.Add(time.Minute), new(int64(20)), new(int64(0))))
	wantState(t, &state, now, 21, "open", "unreconciled")
	applyAt(t, &state, now, event("definite-no-store", start, notStored))
	state.reconcile(other, now, fixture(20, epoch.Add(2*time.Minute), new(int64(0)), new(int64(0))))
	wantOpenWithReconciledCount(t, &state, now, 20)
}

func TestCoveringNativePointRetiresAnAbandonedStart(t *testing.T) {
	state := newCheckpoint(epoch)
	stored := epoch.Add(10 * time.Second)
	applyAt(t, &state, stored, starts(20, stored)...)
	start := epoch.Add(55 * time.Second)
	applyAt(t, &state, start, event("abandoned-start", start, storeStarted))

	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(20, epoch.Add(time.Minute), new(int64(20)), new(int64(0))))
	wantState(t, &state, now, 21, "open", "unreconciled")

	// The receiver exited before requesting storage. The next complete
	// provider interval covers the old try without a second publish.
	now = now.Add(time.Second)
	state.reconcile(other, now, fixture(20, epoch.Add(2*time.Minute), new(int64(0)), new(int64(0))))
	wantOpenWithReconciledCount(t, &state, now, 20)

	// A delayed correction for the covered try must not lower the count again.
	applyAt(t, &state, now, event("backdated-correction", start, notStored))
	wantOpenWithReconciledCount(t, &state, now, 20)
}

func TestCoveringNativePointsPreserveASecondBreachAfterLostConfirmation(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(6 * time.Minute)
	wantState(t, &state, now, 21, "open", "unreconciled")
	cut, recovery := epoch.Add(time.Minute), epoch.Add(2*time.Minute)
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{cut: 20, recovery: 20},
		published:    map[time.Time]int64{cut: 21, recovery: 0},
		acknowledged: map[time.Time]int64{cut: 1, recovery: 0},
	})
	wantOpenWithReconciledCount(t, &state, now, 20)
	for minute := 3; minute <= 6; minute++ {
		end := epoch.Add(time.Duration(minute) * time.Minute)
		now = end.Add(4 * time.Minute)
		state.reconcile(other, now, fixture(20, end, new(int64(0)), new(int64(0))))
	}
	wantState(t, &state, now, 20, "closed", "current")

	second := now.Add(10 * time.Second)
	applyAt(t, &state, second, event("second-breach", second, storeStarted))
	for minute := 7; minute <= 13; minute++ {
		end := epoch.Add(time.Duration(minute) * time.Minute)
		now = end.Add(4*time.Minute + 10*time.Second)
		count, published := int64(20), int64(0)
		if end.After(second) {
			count = 21
			if !end.Add(-time.Minute).After(second) {
				published = 1
			}
		}
		state.reconcile(other, now, fixture(count, end, &published, new(int64(0))))
	}
	wantState(t, &state, now, 21, "open", "current")
}

func TestCoveredNativeAcknowledgmentRepairsAMissingConfirmation(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(7 * time.Minute)
	wantState(t, &state, now, 21, "open", "unreconciled")
	cut, recovery := epoch.Add(time.Minute), epoch.Add(2*time.Minute)
	first := fixture(20, cut, new(int64(21)), new(int64(1)))
	state.reconcile(other, now, first)
	wantState(t, &state, now, 21, "open", "unreconciled")

	first.gauge[recovery], first.published[recovery], first.acknowledged[recovery] = 20, 0, 0
	state.reconcile(other, now, first)
	wantOpenWithReconciledCount(t, &state, now, 20)
}

func TestMissingConfirmationDoesNotMaskLaterAcknowledgments(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	// The first removal has no confirmation record. The remaining
	// removals each have their own record in a later minute.
	for minute := 1; minute <= 3; minute++ {
		at := epoch.Add(time.Duration(minute)*time.Minute + 20*time.Second)
		applyAt(t, &state, at, event(fmt.Sprintf("later-ack-%d", minute), at, acknowledged))
	}

	samples := nativeSample{map[time.Time]int64{}, map[time.Time]int64{}, map[time.Time]int64{}}
	for minute, backlog := range []int64{20, 19, 18} {
		end := epoch.Add(time.Duration(minute+1) * time.Minute)
		samples.gauge[end], samples.published[end], samples.acknowledged[end] = backlog, 0, 1
	}
	samples.published[epoch.Add(time.Minute)] = 21
	now := epoch.Add(7*time.Minute - time.Second)
	state.reconcile(other, now, samples)
	if got := state.evaluate(other, now, countCoverage{}); got.Measurement == "current" && got.Count != 17 {
		t.Fatalf("missing first confirmation masked a later removal: got %+v, physical backlog 17", got)
	}

	// The next independent gauge and delta cover the last logged
	// removal, so the measurement can recover without guessing.
	now = now.Add(time.Second)
	end := epoch.Add(4 * time.Minute)
	samples.gauge[end], samples.published[end], samples.acknowledged[end] = 17, 0, 1
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 17, "closed", "current")
}

func TestSparseNativeDeltasAllowALaterCoveredPointToRepairAnAbandonedStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(20, start)...)
	first := epoch.Add(time.Minute)
	state.reconcile(other, first.Add(3*time.Minute), fixture(20, first, new(int64(20)), new(int64(0))))
	attempt := first.Add(10 * time.Second)
	applyAt(t, &state, first.Add(3*time.Minute), event("receiver-lost-before-publish", attempt, storeStarted))

	second, third := first.Add(time.Minute), first.Add(2*time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(20, second, nil, nil))
	wantState(t, &state, now, 21, "open", "unreconciled")
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{second: 20, third: 20},
		published:    map[time.Time]int64{third: 0},
		acknowledged: map[time.Time]int64{third: 0},
	})
	wantOpenWithReconciledCount(t, &state, now, 20)
}

func TestNativeRecoveryAfterMissingGaugeAndDeltas(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(20, start)...)
	first := epoch.Add(time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(20, first, new(int64(20)), new(int64(0))))
	applyAt(t, &state, now, event("abandoned-try", first.Add(time.Second), storeStarted))

	third, fourth := first.Add(2*time.Minute), first.Add(3*time.Minute)
	samples := fixture(20, third, nil, nil)
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 21, "open", "unreconciled")
	samples.gauge[fourth] = 20
	state.reconcile(other, now, samples)
	wantOpenWithReconciledCount(t, &state, now, 20)
}

func TestSparseNativeAckGapNeedsACorroboratingGauge(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	first := epoch.Add(time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(21, first, new(int64(21)), new(int64(0))))
	wantState(t, &state, now, 21, "open", "current")

	second, third := first.Add(time.Minute), first.Add(2*time.Minute)
	samples := fixture(20, second, nil, new(int64(1)))
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 21, "open", "unreconciled")

	samples.gauge[third] = 20
	state.reconcile(other, now, samples)
	wantOpenWithReconciledCount(t, &state, now, 20)
}

func TestBusyLaneRetiresAnAbandonedStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(20, start)...)
	abandoned := epoch.Add(55 * time.Second)
	nextStore := epoch.Add(70 * time.Second)
	applyAt(t, &state, nextStore,
		event("abandoned", abandoned, storeStarted), event("following-store", nextStore, storeStarted))
	first, second := epoch.Add(time.Minute), epoch.Add(2*time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(20, first, new(int64(20)), new(int64(0))))
	wantState(t, &state, now, 22, "open", "unreconciled")
	state.reconcile(other, now, fixture(21, second, new(int64(1)), new(int64(0))))
	wantState(t, &state, now, 21, "open", "current")
}

func TestOldMissingConfirmationDoesNotDropACrossingPublish(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	samples := nativeSample{map[time.Time]int64{}, map[time.Time]int64{}, map[time.Time]int64{}}
	for minute := 1; minute <= 8; minute++ {
		end := epoch.Add(time.Duration(minute) * time.Minute)
		samples.gauge[end], samples.published[end], samples.acknowledged[end] = 20, 0, 0
	}
	one := epoch.Add(time.Minute)
	samples.published[one], samples.acknowledged[one] = 21, 1
	seven, eight := epoch.Add(7*time.Minute), epoch.Add(8*time.Minute)
	samples.published[seven], samples.acknowledged[seven] = 1, 1
	samples.gauge[eight], samples.published[eight] = 21, 1

	ack := epoch.Add(6*time.Minute + 20*time.Second)
	replacement, crossing := ack.Add(10*time.Second), seven.Add(-time.Second)
	applyAt(t, &state, crossing, event("normal-ack", ack, acknowledged),
		event("replacement", replacement, storeStarted), event("crossing", crossing, storeStarted))
	state.reconcile(other, epoch.Add(11*time.Minute), samples)
	wantState(t, &state, epoch.Add(13*time.Minute), 21, "open", "current")
}

func TestPublishDeltaCannotCoverAnUnrelatedCrossingStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(20, start)...)
	first, second, third := epoch.Add(time.Minute), epoch.Add(2*time.Minute), epoch.Add(3*time.Minute)
	firstCrossing, secondCrossing := first.Add(-time.Second), second.Add(-time.Second)
	ack := first.Add(20 * time.Second)
	applyAt(t, &state, secondCrossing, event("first-crossing-publish", firstCrossing, storeStarted),
		event("confirmed-after-first-crossing", ack, acknowledged),
		event("second-crossing-publish", secondCrossing, storeStarted))

	// The publish delta in the second minute covers the first start.
	// The next start remains outstanding at the second boundary.
	now := secondCrossing.Add(5*time.Minute + 46*time.Second)
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{first: 20, second: 20, third: 21},
		published:    map[time.Time]int64{first: 20, second: 1, third: 1},
		acknowledged: map[time.Time]int64{first: 0, second: 1, third: 0},
	})
	wantState(t, &state, now, 21, "open", "current")
}

func TestLaggedGaugesCannotReplaceConservedCountAfterLostAcknowledgment(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(20, start)...)
	one, two, three := epoch.Add(time.Minute), epoch.Add(2*time.Minute), epoch.Add(3*time.Minute)
	a, b := one.Add(10*time.Second), one.Add(11*time.Second)
	applyAt(t, &state, b, event("first-new-store", a, storeStarted), event("second-new-store", b, storeStarted))

	samples := nativeSample{
		gauge:        map[time.Time]int64{one: 20, two: 20, three: 20},
		published:    map[time.Time]int64{one: 20, two: 2},
		acknowledged: map[time.Time]int64{one: 0, two: 1, three: 0},
	}
	now := epoch.Add(8 * time.Minute)
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 22, "open", "unreconciled")

	four, five := epoch.Add(4*time.Minute), epoch.Add(5*time.Minute)
	samples.gauge[four], samples.gauge[five] = 21, 21
	samples.acknowledged[four], samples.acknowledged[five] = 0, 0
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 21, "open", "current")
}

func TestExpiredNativeCursorRecoversFromCoveredJournalAgreement(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	first := epoch.Add(time.Minute)
	state.reconcile(other, epoch.Add(6*time.Minute), fixture(21, first, new(int64(21)), new(int64(0))))
	wantState(t, &state, epoch.Add(6*time.Minute), 21, "open", "current")

	now := epoch.Add(40 * time.Minute)
	before, after := now.Add(-5*time.Minute), now.Add(-4*time.Minute)
	ack := before.Add(10 * time.Second)
	applyAt(t, &state, now, event("confirmed-during-native-outage", ack, acknowledged))
	samples := fixture(20, after, nil, new(int64(1)))
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 20, "open", "unreconciled")

	samples.gauge[before] = 21
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 20, "closed", "current")
}

func TestExpiredNativeCursorChecksAnUnloggedAcknowledgmentInTheTail(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	first := epoch.Add(time.Minute)
	state.reconcile(other, epoch.Add(6*time.Minute), fixture(21, first, new(int64(21)), new(int64(0))))
	now := epoch.Add(40 * time.Minute)
	state.compact(now)
	before, after, tail := now.Add(-5*time.Minute), now.Add(-4*time.Minute), now.Add(-3*time.Minute)
	samples := nativeSample{
		gauge:        map[time.Time]int64{before: 21, after: 21},
		published:    map[time.Time]int64{after: 0},
		acknowledged: map[time.Time]int64{after: 0, tail: 1},
	}
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 21, "open", "unreconciled")

	next := tail.Add(time.Minute)
	samples.gauge[tail], samples.gauge[next] = 20, 20
	samples.published[next], samples.acknowledged[next] = 0, 0
	now = now.Add(time.Minute)
	state.reconcile(other, now, samples)
	wantOpenWithReconciledCount(t, &state, now, 20)

	ack := next.Add(20 * time.Second)
	applyAt(t, &state, now, event("confirmed-after-tail-gap", ack, acknowledged))
	now = now.Add(time.Minute)
	state.reconcile(other, now, fixture(19, next.Add(time.Minute), new(int64(0)), new(int64(1))))
	wantOpenWithReconciledCount(t, &state, now, 19)
	end := next.Add(2 * time.Minute)
	now = end.Add(4 * time.Minute)
	state.reconcile(other, now, fixture(19, end, new(int64(0)), new(int64(0))))
	wantState(t, &state, now, 19, "closed", "current")
}

func TestRebaseKeepsTheSupportedStreakAfterCountBlindness(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(20, start)...)
	first := epoch.Add(time.Minute)
	state.reconcile(other, epoch.Add(4*time.Minute), fixture(20, first, new(int64(20)), new(int64(0))))
	state.Lanes[other].BlindThrough = first.Add(time.Second).UnixNano()
	breach := first.Add(10 * time.Second)
	applyAt(t, &state, breach, event("breach-1", breach, storeStarted), event("breach-2", breach, storeStarted))
	second, third := first.Add(time.Minute), first.Add(2*time.Minute)
	now := epoch.Add(6 * time.Minute)
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{second: 21, third: 21},
		published:    map[time.Time]int64{second: 2, third: 0},
		acknowledged: map[time.Time]int64{second: 1, third: 0},
	})
	wantState(t, &state, now, 21, "closed", "current")
	wantState(t, &state, now.Add(time.Minute), 21, "open", "current")
}

func TestSettledAcknowledgmentsReturnLaneToHealthy(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(22, start)...)
	now := epoch.Add(7 * time.Minute)
	wantState(t, &state, now, 22, "open", "unreconciled")
	for i := range 2 {
		applyAt(t, &state, now, event(fmt.Sprintf("ack-%d", i), now, acknowledged))
	}
	wantState(t, &state, now.Add(time.Minute), 20, "open", "unreconciled")
	state.reconcile(other, now.Add(time.Minute), fixture(22, epoch.Add(time.Minute), new(int64(22)), new(int64(0))))
	if got := state.evaluate(other, now.Add(time.Minute), countCoverage{delayed: true}); got.State != "open" || got.Measurement != "unreconciled" {
		t.Fatalf("incomplete count batch ended the incident: %+v", got)
	}
	wantState(t, &state, now.Add(time.Minute), 20, "open", "unreconciled")
	for minute := 2; minute <= 8; minute++ {
		end := epoch.Add(time.Duration(minute) * time.Minute)
		count, acked := int64(22), int64(0)
		if minute == 7 {
			count, acked = 20, 2
		} else if minute > 7 {
			count = 20
		}
		state.reconcile(other, end.Add(4*time.Minute), fixture(count, end, new(int64(0)), &acked))
	}
	now = epoch.Add(12 * time.Minute)
	wantState(t, &state, now, 20, "closed", "current")
	applyAt(t, &state, now.Add(time.Minute), event("new-start", now.Add(time.Minute), storeStarted))
	wantState(t, &state, now.Add(4*time.Minute), 21, "closed", "current")
}

func TestRestartRestoresOpenAndDeduplicatesThePhysicalLogEntry(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(6 * time.Minute)
	wantState(t, &state, now, 21, "open", "unreconciled")
	state.Last = now.UnixNano()
	body, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := decodeCheckpoint(body, now)
	if err != nil {
		t.Fatal(err)
	}
	applyAt(t, &restored, now, starts(21, start)...)
	wantState(t, &restored, now, 21, "open", "unreconciled")
}

func TestCheckpointRedeliveryDoesNotSuppressAnOverdueBacklogPage(t *testing.T) {
	store := &memoryCheckpoint{generation: 1}
	published := epoch.Add(15 * time.Second)
	traffic := starts(21, epoch.Add(10*time.Second))
	batch := make([]delivery, 0, len(traffic))
	for i, e := range traffic {
		batch = append(batch, relayedEvent(fmt.Sprint(i), published, e))
	}
	lostAck := errors.New("count acknowledgment interrupted")
	worker := evaluator{
		store: store, generation: 1, state: newCheckpoint(epoch),
		ack: func(context.Context, []string) error { return lostAck },
		emit: func(r reading) error {
			if r.Lane == "other" && (r.Count != 21 || r.State != "closed") {
				t.Errorf("first reading before five minutes = %+v", r)
			}
			return nil
		},
	}
	if err := worker.commit(t.Context(), epoch.Add(20*time.Second), batch, nil); !errors.Is(err, lostAck) {
		t.Fatalf("first commit = %v, want interrupted acknowledgment", err)
	}
	restart := epoch.Add(6 * time.Minute)
	state, err := decodeCheckpoint(store.body, restart)
	if err != nil {
		t.Fatal(err)
	}
	worker.state = state
	var reportedOther int
	var acknowledgedIDs []string
	worker.ack = func(_ context.Context, ids []string) error {
		acknowledgedIDs = append(acknowledgedIDs, ids...)
		return nil
	}
	worker.emit = func(r reading) error {
		if r.Lane == "other" {
			reportedOther++
			if r.Count != 21 || r.State != "open" {
				t.Errorf("restored reading after six minutes = %+v, want backlog open with 21", r)
			}
		}
		return nil
	}
	batch = append(batch, delivery{ackID: "live-relay", batch: &countBatch{observed: restart}})
	if err := worker.commit(t.Context(), restart, batch, nil); err != nil {
		t.Fatal(err)
	}
	wantIDs := make([]string, 0, len(batch))
	for _, d := range batch {
		wantIDs = append(wantIDs, d.ackID)
	}
	if reportedOther != 1 || !slices.Equal(acknowledgedIDs, wantIDs) {
		t.Fatalf("restored commit emitted %d other readings and ACKed %v, want one reading and %v", reportedOther, acknowledgedIDs, wantIDs)
	}
}

func TestBacklogClosesWhenBothNativeAndSettledCountsFallUnderContinuousTraffic(t *testing.T) {
	state := newCheckpoint(epoch)
	first := epoch.Add(time.Second)
	applyAt(t, &state, first, starts(21, first)...)
	samples := nativeSample{map[time.Time]int64{}, map[time.Time]int64{}, map[time.Time]int64{}}
	for minute := range 7 {
		start := epoch.Add(time.Duration(minute) * time.Minute)
		at := start.Add(time.Minute)
		var arrivals []countEvent
		for i := range 118 {
			publish := start.Add(time.Duration(i+1) * 500 * time.Millisecond)
			id := fmt.Sprintf("steady-%d-%d", minute, i)
			arrivals = append(arrivals, event(id+"-start", publish, storeStarted),
				event(id+"-confirm", publish.Add(50*time.Millisecond), acknowledged))
		}
		count, published, confirmed := int64(21), int64(118), int64(118)
		if minute == 0 {
			published += 21
		}
		if minute == 6 {
			wantState(t, &state, start, 21, "open", "unreconciled")
			arrivals = append(arrivals, event("restored-work-confirm", start.Add(time.Second), acknowledged))
			count, confirmed = 20, 119
		}
		applyAt(t, &state, at, arrivals...)
		samples.gauge[at], samples.published[at], samples.acknowledged[at] = count, published, confirmed
	}
	now := epoch.Add(10 * time.Minute)
	state.reconcile(other, now, samples)
	wantState(t, &state, now, 20, "closed", "current")
	again := now.Add(time.Second)
	applyAt(t, &state, again, event("second-breach", again, storeStarted))
	if got := state.evaluate(other, again.Add(4*time.Minute+59*time.Second), countCoverage{}); got.State != "closed" || got.Count != 21 {
		t.Fatalf("second breach before five minutes = %+v", got)
	}
	wantState(t, &state, again.Add(6*time.Minute), 21, "open", "unreconciled")
}

func TestOldCountCannotBeAppliedAgainAfterJournalExpires(t *testing.T) {
	state := newCheckpoint(epoch)
	at := epoch.Add(time.Second)
	applyAt(t, &state, at, starts(21, at)...)
	now := epoch.Add(time.Hour)
	state.compact(now)
	if got := len(state.Lanes[other].Journal); got != 0 {
		t.Fatalf("expired journal length = %d", got)
	}
	applyAt(t, &state, now, starts(21, at)...)
	wantState(t, &state, now, 21, "closed", "unreconciled")
}

func TestPopulatedCheckpointCanReconcileAndCompactWithoutLifetimeTotals(t *testing.T) {
	initial := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &initial, start, starts(22, start)...)
	confirmed := epoch.Add(20 * time.Second)
	applyAt(t, &initial, confirmed, event("logged-confirmation", confirmed, acknowledged))
	initial.Last = confirmed.UnixNano()
	for l := range laneCount {
		initial.Lanes[l] = laneState{
			BaseAt: initial.Seed, NativeAt: initial.Seed, Journal: initial.Lanes[l].Journal,
		}
	}
	body, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	state, err := decodeCheckpoint(body, epoch)
	if err != nil {
		t.Fatal(err)
	}

	first, second := epoch.Add(time.Minute), epoch.Add(2*time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{first: 20, second: 20},
		published:    map[time.Time]int64{first: 22, second: 0},
		acknowledged: map[time.Time]int64{first: 2, second: 0},
	})
	wantState(t, &state, now, 20, "closed", "current")
	state.compact(epoch.Add(16 * time.Minute))
	applyAt(t, &state, epoch.Add(16*time.Minute), event("new-confirmation", now, acknowledged))
	state.compact(epoch.Add(18 * time.Minute))
	state.Last = epoch.Add(18 * time.Minute).UnixNano()
	body, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	state, err = decodeCheckpoint(body, epoch)
	if err != nil {
		t.Fatal(err)
	}
	wantState(t, &state, epoch.Add(18*time.Minute), 19, "closed", "unreconciled")
}

type memoryCheckpoint struct {
	mu         sync.Mutex
	generation int64
	body       []byte
}

func (m *memoryCheckpoint) replace(ctx context.Context, generation int64, body []byte) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if m.generation != generation {
		return 0, errConflict
	}
	m.generation++
	m.body = slices.Clone(body)
	return m.generation, nil
}

type slowCheckpoint struct {
	*memoryCheckpoint
	delay time.Duration
}

func (s slowCheckpoint) replace(ctx context.Context, generation int64, body []byte) (int64, error) {
	timer := time.NewTimer(s.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
		return s.memoryCheckpoint.replace(ctx, generation, body)
	}
}

func TestRestartCanDurablyWriteBeforeAcknowledgingAfterSlowStorage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := newCheckpoint(epoch)
		at := epoch.Add(time.Second)
		applyAt(t, &state, at, starts(2, at)...)
		store := &memoryCheckpoint{generation: 7}
		published := make(map[string]int)
		acknowledged := 0
		worker := evaluator{
			store: slowCheckpoint{memoryCheckpoint: store, delay: 11 * time.Second}, generation: 7, state: state,
			emit: func(report reading) error {
				if store.generation != 8 {
					t.Fatal("reported before durable replacement")
				}
				published[report.Lane]++
				return nil
			},
			ack: func(context.Context, []string) error {
				if store.generation != 8 {
					t.Fatal("acknowledged before durable replacement")
				}
				acknowledged++
				return nil
			},
		}
		next := event("after-restart", at.Add(time.Second), storeStarted)
		batch := []delivery{relayedEvent("after-restart", at.Add(time.Second), next)}
		now := at.Add(time.Minute)
		if err := worker.commit(t.Context(), now, batch, nil); err != nil {
			t.Fatalf("first commit of a populated restart: %v", err)
		}
		saved, err := decodeCheckpoint(store.body, epoch)
		if err != nil || saved.Lanes[other].estimate(now.UnixNano(), 20).count != 3 {
			t.Fatalf("restart write did not retain both prior counts and the newly acknowledged count: %v", err)
		}
		if err := worker.commit(t.Context(), now.Add(checkpointInterval), batch, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("slow committed writer's next attempt = %v, want deadline exceeded", err)
		}
		if store.generation != 8 || acknowledged != 1 ||
			len(published) != 2 || published["ci"] != 1 || published["other"] != 1 {
			t.Fatalf("one durable commit must produce one acknowledgment and one report per work lane, got generation %d, %d acknowledgment(s), reports %v",
				store.generation, acknowledged, published)
		}
	})
}

func TestSameGenerationWriterCannotAcknowledgeOrReport(t *testing.T) {
	ctx := context.Background()
	store := &memoryCheckpoint{generation: 1}
	now := epoch.Add(time.Minute)
	type outcome struct {
		ack, published bool
		err            error
	}
	results := make(chan outcome, 2)
	goWriter := func(id string) {
		var result outcome
		worker := evaluator{
			store: store, generation: 1, state: newCheckpoint(epoch),
			ack:  func(context.Context, []string) error { result.ack = true; return nil },
			emit: func(reading) error { result.published = true; return nil },
		}
		entry := event(id, epoch.Add(time.Second), storeStarted)
		result.err = worker.commit(ctx, now, []delivery{relayedEvent(id, now, entry)}, nil)
		results <- result
	}
	go goWriter("writer-1")
	go goWriter("writer-2")
	wins, conflicts := 0, 0
	for range 2 {
		got := <-results
		switch {
		case got.err == nil && got.ack && got.published:
			wins++
		case errors.Is(got.err, errConflict) && !got.ack && !got.published:
			conflicts++
		default:
			t.Fatalf("writer outcome = %+v", got)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("%d wins and %d conflicts, want one of each", wins, conflicts)
	}
	state, err := decodeCheckpoint(store.body, now)
	if err != nil {
		t.Fatal(err)
	}
	wantState(t, &state, now, 1, "closed", "unreconciled")
}

func TestRestartAfterTheJournalWindowCanReportANewBreach(t *testing.T) {
	start := epoch.Add(time.Second)
	state := newCheckpoint(epoch)
	applyAt(t, &state, start, starts(20, start)...)
	first := epoch.Add(time.Minute)
	now := epoch.Add(5 * time.Minute)
	state.reconcile(other, now, fixture(20, first, new(int64(20)), new(int64(0))))
	store := &memoryCheckpoint{generation: 1}
	var last reading
	worker := evaluator{
		store: store, generation: 1, state: state,
		emit: func(r reading) error {
			if r.Lane == "other" {
				last = r
			}
			return nil
		},
		ack: func(context.Context, []string) error { return nil },
	}
	progress := []delivery{{ackID: "before-stop", batch: &countBatch{observed: now}}}
	if err := worker.commit(t.Context(), now, progress, nil); err != nil {
		t.Fatal(err)
	}

	now = now.Add(16 * time.Minute)
	restored, err := decodeCheckpoint(store.body, now)
	if err != nil {
		t.Fatal(err)
	}
	worker.state = restored
	progress = []delivery{{ackID: "after-stop", batch: &countBatch{observed: now}}}
	if err := worker.commit(t.Context(), now, progress, nil); err != nil {
		t.Fatal(err)
	}
	if last.Measurement != "unreconciled" || last.Transport != "untrusted" {
		t.Fatalf("restart with live relay progress and no covering point reported %+v", last)
	}
	breach := now.Add(10 * time.Second)
	a := event("first-store-after-restart", breach, storeStarted)
	b := event("second-store-after-restart", breach, storeStarted)
	batch := []delivery{relayedEvent("new-a", breach, a), relayedEvent("new-b", breach, b)}
	if err := worker.commit(t.Context(), breach, batch, nil); err != nil {
		t.Fatal(err)
	}

	provider := nativeSample{
		gauge:        map[time.Time]int64{now: 19, now.Add(time.Minute): 21, now.Add(2 * time.Minute): 21},
		published:    map[time.Time]int64{},
		acknowledged: map[time.Time]int64{},
	}
	for end := first.Add(time.Minute); !end.After(now.Add(3 * time.Minute)); end = end.Add(time.Minute) {
		provider.published[end], provider.acknowledged[end] = 0, 0
	}
	provider.acknowledged[epoch.Add(11*time.Minute)] = 1
	provider.published[now.Add(time.Minute)] = 2
	var samples nativeRead
	samples.samples[other] = provider
	now = breach.Add(6 * time.Minute)
	progress = []delivery{{ackID: "live-relay", batch: &countBatch{observed: now}}}
	if err := worker.commit(t.Context(), now, progress, &samples); err != nil {
		t.Fatal(err)
	}
	if last.Count != 21 || last.State != "open" || last.Measurement != "current" {
		t.Fatalf("covered breach after restart = %+v, want 21/open/current", last)
	}
}

func TestCanceledCheckpointHasNoAcknowledgmentOrOutput(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	stop()
	store := &memoryCheckpoint{generation: 1}
	worker := evaluator{
		store: store, generation: 1, state: newCheckpoint(epoch),
		ack:  func(context.Context, []string) error { t.Fatal("acknowledged a canceled checkpoint"); return nil },
		emit: func(reading) error { t.Fatal("reported a canceled checkpoint"); return nil },
	}
	entry := event("cancelled", epoch.Add(time.Second), storeStarted)
	if err := worker.commit(ctx, epoch.Add(time.Minute), []delivery{relayedEvent("a", epoch, entry)}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("commit = %v, want context canceled", err)
	}
	if store.generation != 1 {
		t.Fatalf("generation = %d, want original generation 1", store.generation)
	}
}

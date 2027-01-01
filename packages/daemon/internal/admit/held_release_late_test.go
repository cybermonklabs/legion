package admit

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func lateRelease(t *testing.T) (*Admission, map[string]heldSummary) {
	t.Helper()
	admission := New(record.NewStore(), nil, 1, testProject, nil)
	admission.holdDeferred(map[string]intake.DispatchIssue{
		"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5},
		"LEGION-2": {Key: "LEGION-2", Status: "todo", Seq: 5},
	}, intake.BarrierAt(heldSource, 10))
	releasing := admission.releasable(consumerAt(admission, 10, false))
	if len(releasing) != 2 {
		t.Fatalf("the release at the target takes %d holds, want both", len(releasing))
	}
	return admission, releasing
}

func stillHeld(admission *Admission) map[string]intake.DispatchIssue {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	held := make(map[string]intake.DispatchIssue, len(admission.pending))
	for key, hold := range admission.pending {
		held[key] = hold.summary
	}
	return held
}

func TestAReleaseClearsOnlyTheHoldsItApplied(t *testing.T) {
	t.Parallel()
	admission, releasing := lateRelease(t)
	admission.refreshHeldSummary(intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7})

	admission.clearReleased(releasing)
	held := stillHeld(admission)
	if got, ok := held["LEGION-1"]; !ok || got.Seq != 7 || got.Status != "backlog" {
		t.Errorf("LEGION-1 held %t at seq %d, status %q; want it held at its refreshed summary, seq 7: the release applied seq 5", ok, got.Seq, got.Status)
	}
	if got, ok := held["LEGION-2"]; ok {
		t.Errorf("LEGION-2 held = %+v, want it cleared: the release applied its summary", got)
	}
}

func TestAReholdSinceTheReleaseStaysHeld(t *testing.T) {
	t.Parallel()
	admission, releasing := lateRelease(t)
	admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5}}, intake.BarrierAt(heldSource, 20))

	admission.clearReleased(releasing)
	held := stillHeld(admission)
	if _, ok := held["LEGION-1"]; !ok {
		t.Errorf("LEGION-1 is not held, want it held: a Reconcile held it again after the release took its snapshot")
	}
	if got, ok := held["LEGION-2"]; ok {
		t.Errorf("LEGION-2 held = %+v, want it cleared: the release applied its summary", got)
	}
}

func TestAQuietPositionProofCannotReleaseAReplacementHoldAtTheSameTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		position intake.DispatchConsumerPosition
		stale    int
	}{
		{name: "quiet coverage", position: intake.DispatchConsumerPosition{CoveredThrough: 10}},
		{name: "idle", position: intake.DispatchConsumerPosition{AckFloorStream: 9, Idle: true}},
		{name: "busy lanes beside idle lanes", position: intake.DispatchConsumerPosition{AckFloorStream: 9, CoveredThrough: 11}},
		{name: "sufficient acknowledgement with coverage", position: intake.DispatchConsumerPosition{AckFloorStream: 10, CoveredThrough: 11}, stale: 2},
		{name: "sufficient acknowledgement while idle", position: intake.DispatchConsumerPosition{AckFloorStream: 10, Idle: true}, stale: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admission, _ := lateRelease(t)
			version, target := admission.HoldBarrier()
			confirmed := tc.position
			confirmed.HoldVersion, confirmed.Source = version, heldSource
			if got := len(admission.releasable(confirmed)); got != 2 {
				t.Fatalf("control: proof for hold version %d can release %d roots, want two", version, got)
			}

			admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 6}}, target)
			next, sameTarget := admission.HoldBarrier()
			if next == version || sameTarget != target {
				t.Fatalf("replacement hold = (%d, %s), want a new version at target %s", next, sameTarget, target)
			}
			if got := len(admission.releasable(confirmed)); got != tc.stale {
				t.Fatalf("the old position can release %d roots after a replacement hold, want %d", got, tc.stale)
			}
			confirmed.HoldVersion = next
			if got := len(admission.releasable(confirmed)); got != 2 {
				t.Fatalf("confirmation for the replacement hold can release %d roots, want two", got)
			}
		})
	}
}

func TestAnIdleReadReleasesOnlyTheHoldItWasReadFor(t *testing.T) {
	t.Parallel()
	admission, _ := lateRelease(t)
	version, _ := admission.HoldBarrier()
	const target = 10
	for _, tc := range []struct {
		name     string
		position intake.DispatchConsumerPosition
		want     int
	}{
		{name: "quiet coverage that names no hold", position: intake.DispatchConsumerPosition{CoveredThrough: target}},
		{name: "coverage beside a lower ack floor that names no hold", position: intake.DispatchConsumerPosition{AckFloorStream: target - 1, CoveredThrough: target + 1}},
		{name: "an idle read short of the target that names no hold", position: intake.DispatchConsumerPosition{AckFloorStream: target - 1, Idle: true}},
		{name: "an idle read short of the target for this hold", position: intake.DispatchConsumerPosition{AckFloorStream: target - 1, Idle: true, HoldVersion: version}, want: 2},
		{name: "an ack floor at the target, whatever hold it was read for", position: intake.DispatchConsumerPosition{AckFloorStream: target, Idle: true}, want: 2},
	} {
		tc.position.Source = heldSource
		if got := len(admission.releasable(tc.position)); got != tc.want {
			t.Errorf("%s can release %d roots, want %d", tc.name, got, tc.want)
		}
	}
}

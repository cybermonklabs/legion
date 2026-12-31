package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestHeldWorkIsReleasedOnlyByAPositionOfItsConsumer(t *testing.T) {
	t.Parallel()
	const earlier, current = intake.DispatchSource("the consumer of the earlier stream"), intake.DispatchSource("the consumer that runs")
	hold := func(admission *Admission, key string, target intake.RecoveryBarrier) {
		admission.holdDeferred(map[string]intake.DispatchIssue{key: {Key: key, Status: "todo", Seq: 5}}, target)
	}
	at := func(admission *Admission, source intake.DispatchSource, floor int64) intake.DispatchConsumerPosition {
		version, _ := admission.HoldBarrier()
		return intake.DispatchConsumerPosition{AckFloorStream: floor, HoldVersion: version, Source: source}
	}
	release := func(t *testing.T, admission *Admission, position intake.DispatchConsumerPosition, want int) {
		t.Helper()
		releasing := admission.releasable(position)
		if len(releasing) != want {
			t.Fatalf("%+v can release %d holds, want %d", position, len(releasing), want)
		}
		admission.clearReleased(releasing)
	}
	retarget := func(t *testing.T, admission *Admission, next intake.RecoveryBarrier) {
		t.Helper()
		version, barrier := admission.HoldBarrier()
		if !admission.Retarget(version, barrier, next) {
			t.Fatalf("the held work took no new target %s in place of %s", next, barrier)
		}
		if after, _ := admission.HoldBarrier(); after == version {
			t.Fatalf("the new target left the hold version at %d", after)
		}
	}
	for _, row := range []struct {
		name string
		run  func(*testing.T, *Admission)
	}{
		{"a later hold does not wait for the target of one that has ended", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 100))
			release(t, a, at(a, current, 100), 1)
			hold(a, "LEGION-2", intake.BarrierAt(current, 1))
			release(t, a, at(a, current, 1), 1)
		}},
		{"holds of two consumers wait for a new target", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(earlier, 100))
			hold(a, "LEGION-2", intake.BarrierAt(current, 1))
			release(t, a, at(a, earlier, 100), 0)
			release(t, a, at(a, current, 100), 0)
			retarget(t, a, intake.BarrierAt(current, 1))
			release(t, a, at(a, current, 1), 2)
		}},
		{"a position of the earlier consumer that is applied late", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(earlier, 100))
			late := at(a, earlier, 100)
			release(t, a, late, 1)
			hold(a, "LEGION-2", intake.BarrierAt(current, 1))
			release(t, a, late, 0)
			late.HoldVersion, _ = a.HoldBarrier()
			release(t, a, late, 0)
		}},
		{"an acknowledgement read before the hold", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 5))
			short, enough := at(a, current, 6), at(a, current, 7)
			hold(a, "LEGION-2", intake.BarrierAt(current, 7))
			release(t, a, short, 0)
			release(t, a, enough, 2)
		}},
		{"an acknowledgement read before the new target", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 5))
			short, enough := at(a, current, 6), at(a, current, 7)
			retarget(t, a, intake.BarrierAt(current, 7))
			release(t, a, short, 0)
			release(t, a, enough, 1)
		}},
		{"an acknowledgement of another consumer than the target's", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(earlier, 5))
			early := at(a, earlier, 9)
			release(t, a, at(a, current, 9), 0)
			retarget(t, a, intake.BarrierAt(current, 7))
			release(t, a, early, 0)
			release(t, a, at(a, current, 7), 1)
		}},
		{"what was inferred before the new target", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 5))
			covered, idle := at(a, current, 4), at(a, current, 4)
			covered.CoveredThrough, idle.Idle = 9, true
			retarget(t, a, intake.BarrierAt(current, 7))
			release(t, a, covered, 0)
			release(t, a, idle, 0)
			covered.HoldVersion, _ = a.HoldBarrier()
			release(t, a, covered, 1)
		}},
		{"a duplicate listing keeps an inferred consumer position usable", func(t *testing.T, a *Admission) {
			read := func() {
				a.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {
					Key: "LEGION-1", Status: "todo", Seq: 5,
					TaskRootHistory: &intake.TaskRootHistoryRead{After: 3, Through: 5},
				}}, intake.BarrierAt(current, 5))
			}
			read()
			position := at(a, current, 4)
			position.CoveredThrough = 5
			read()
			release(t, a, position, 1)
		}},
		{"a duplicate listing leaves a release in progress current", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 5))
			releasing := a.releasable(at(a, current, 5))
			if len(releasing) != 1 {
				t.Fatalf("the consumer reached the hold, but can release %d listings, want 1", len(releasing))
			}
			hold(a, "LEGION-1", intake.BarrierAt(current, 5))
			a.clearReleased(releasing)
			if a.HoldsIssue("LEGION-1") {
				t.Fatal("the duplicate kept the listing after its release committed")
			}
		}},
		{"a changed listing at the same revision invalidates an inferred consumer position", func(t *testing.T, a *Admission) {
			target := intake.BarrierAt(current, 5)
			hold(a, "LEGION-1", target)
			position := at(a, current, 4)
			position.CoveredThrough = 5
			a.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {
				Key: "LEGION-1", Status: "todo", Seq: 5, Title: "New observation from the same revision",
			}}, target)
			release(t, a, position, 0)
			releasing := a.releasable(at(a, current, 5))
			if got := releasing["LEGION-1"].summary.Title; got != "New observation from the same revision" {
				t.Fatalf("the held listing has title %q after the changed read", got)
			}
		}},
		{"an equal listing with a higher target still raises the barrier", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 5))
			short := at(a, current, 6)
			short.CoveredThrough = 9
			hold(a, "LEGION-1", intake.BarrierAt(current, 7))
			release(t, a, short, 0)
			release(t, a, at(a, current, 7), 1)
		}},
		{"a hold that comes while the new target is read", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(earlier, 100))
			version, barrier := a.HoldBarrier()
			hold(a, "LEGION-2", intake.BarrierAt(current, 7))
			if a.Retarget(version, barrier, intake.BarrierAt(current, 5)) {
				t.Fatal("a target read before a listing was held serves that listing")
			}
			release(t, a, at(a, current, 5), 0)
		}},
		{"two recoveries of one consumer that end out of order", func(t *testing.T, a *Admission) {
			hold(a, "LEGION-1", intake.BarrierAt(current, 7))
			hold(a, "LEGION-2", intake.BarrierAt(current, 5))
			release(t, a, at(a, current, 6), 0)
			release(t, a, at(a, current, 7), 2)
		}},
		{"no held work takes a new target", func(t *testing.T, a *Admission) {
			version, barrier := a.HoldBarrier()
			if a.Retarget(version, barrier, intake.BarrierAt(current, 5)) {
				t.Fatal("an admission that holds nothing took a target")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, New(record.NewStore(), nil, 1, testProject, nil))
		})
	}
}

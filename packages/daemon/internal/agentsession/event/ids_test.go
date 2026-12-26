package event

import (
	"testing"

	"github.com/google/uuid"
)

func TestStopIDsRoundTrip(t *testing.T) {
	t.Parallel()
	parent := uuid.MustParse("d0d098a4-ab58-4d08-b2e4-94513b478ab4")
	child := uuid.MustParse("ad9c02f8-a43b-498d-a35c-7099065e3cad")
	if got, want := StopTreeDeliveryID(parent, 41), "stop:"+parent.String()+":41"; got != want {
		t.Errorf("StopTreeDeliveryID = %q, want %q", got, want)
	}
	if got, want := StopReleaseDeliveryID(9), "stop-release:9"; got != want {
		t.Errorf("StopReleaseDeliveryID = %q, want %q", got, want)
	}
	if got, want := ChildResultDeliveryID(child, "call-7"), "child-result:"+child.String()+":call-7"; got != want {
		t.Errorf("ChildResultDeliveryID = %q, want %q", got, want)
	}
}

func TestStopKinds(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{
		KindStopRequested, KindStopChildren, KindStopComplete, KindChildStopped,
		KindHoldSet, KindHoldReleased, KindProcessesEnded, KindProcessesLost,
		KindEvidenceAsked, KindCallsFenced, KindMigrated,
	} {
		if !kind.Valid() {
			t.Errorf("new kind %q is not valid", kind)
		}
	}
	for _, kind := range []Kind{"close_requested", "session_ended", "child_end_published"} {
		if kind.Valid() {
			t.Errorf("removed kind %q is valid", kind)
		}
	}
	if TurnCode("closed").Valid() {
		t.Error("closed is not a valid turn code")
	}
}

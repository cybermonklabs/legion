package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestAChangeOfAKindThisBuildDoesNotDeclareMarksNoView: while a release rolls, the previous
// release's builds still log their Legion kinds into delivery_changes, which this build declares
// none of and no view of it reads. Such a change marks no view of any kind, whatever it names,
// where a fall-through to the delivery rows' rule would recompute every timeline on each of them.
func TestAChangeOfAKindThisBuildDoesNotDeclareMarksNoView(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	const kind = "issue_filings"
	if slices.Contains(delivery.ChangeKinds, kind) {
		t.Fatalf("%s is a kind this build declares, so it shows nothing of an undeclared one", kind)
	}
	change := delivery.Change{Seq: 1, Kind: kind, Repo: "INFRA", Ref: "INFRA-7", TNew: &now}
	for name := range deliveryLiveKinds {
		view := &deliveryView{
			spec:   deliveryLiveSpec{kind: name, project: change.Repo, issue: change.Ref, preset: 7},
			issues: map[string]struct{}{change.Ref: {}},
		}
		if view.touchedBy(change, now) {
			t.Errorf("a change of the undeclared kind %s touched the %s view", kind, name)
		}
	}
	// The control: a declared kind the same view reads does mark it.
	timeline := &deliveryView{spec: deliveryLiveSpec{kind: deliveryLiveTimeline, preset: 7}}
	if !timeline.touchedBy(delivery.Change{Seq: 2, Kind: delivery.ChangeKindSettings}, now) {
		t.Error("a settings change did not touch the timeline view")
	}
}

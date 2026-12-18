package raw_test

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestTheRecordChargesOnlyHalfAnHourForTheProvenGonePod(t *testing.T) {
	t.Parallel()
	w, err := raw.Build("testdata/raw/pod-gone", raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	at := func(clock string) time.Time {
		value, err := time.Parse(time.RFC3339, "2001-03-05T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	issue := w.Issues["ACME-1"]
	// The fixture's slot and turn end at 10:00, but the planning visit stays open.
	want := []window.PodSpan{{Pod: "00000000-0000-4000-8000-000000000011", Start: at("09:30:00"), End: at("10:30:00")}}
	if len(issue.Timeline.Pods) != 1 || issue.Timeline.Pods[0] != want[0] {
		t.Errorf("pods=%+v; want %+v", issue.Timeline.Pods, want)
	}
	score := sim.Score(w)
	if score.WaitingPodHours == nil {
		t.Fatal("waiting pod hours unavailable; want 0.5")
	}
	if *score.WaitingPodHours != 0.5 {
		t.Errorf("waiting pod hours=%g; want 0.5 (10:00-10:30 only)", *score.WaitingPodHours)
	}
}

package fit

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestAForecastWithNoFittedLoopReadsNoLoopOfItsWindow proves R5's rule that a forecast takes
// its conflicts and their loops from the models fitted on the other windows, also where those
// windows hold no whole conflict loop: a forecast whose models hold no loop reads none of the
// held-out window's. Lengthening the rework of ACME-3's recorded conflict loop in the held-out
// window must move no forecast, and no distribution the forecast drew from may be the held-out
// window's own record.
func TestAForecastWithNoFittedLoopReadsNoLoopOfItsWindow(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	// The models of two windows whose record holds no whole conflict loop: a models file of
	// such a fit holds no "loops" key (Models.Loops is omitempty).
	models.Loops = nil
	seeds := []uint64{1, 2, 3, 4, 5}

	held := forecastOf(t, fixture(t, "three", "2001-03-07", 10), models, seeds)
	for _, drawn := range held.Distributions {
		if strings.Contains(drawn.From, "window's own") {
			t.Errorf("the forecast drew %s from %q: a forecast reads no length or outcome of the window it holds out",
				drawn.Name, drawn.From)
		}
	}

	longer := fixture(t, "three", "2001-03-07", 10)
	three := longer.W.Issues["ACME-3"]
	// ACME-3's record is implementing, a merge that conflicts and moves back, the rework in
	// implementing and the merge (fixtureWindow): its pieces 2 and 3 are the conflict loop.
	if len(three.Timeline.Segments) != 4 || three.Timeline.Segments[1].Outcome != "conflict" {
		t.Fatalf("the fixture's ACME-3 is not the four pieces with a conflict loop this test reads: %+v",
			three.Timeline.Segments)
	}
	const more = 2 * time.Hour
	three.Timeline.Segments[2].End = three.Timeline.Segments[2].End.Add(more)
	three.Timeline.Segments[3].Start = three.Timeline.Segments[3].Start.Add(more)
	three.Timeline.Segments[3].End = three.Timeline.Segments[3].End.Add(more)
	three.Timeline.Turns[2].End = three.Timeline.Turns[2].End.Add(more)
	three.Timeline.Turns[3].Start = three.Timeline.Turns[3].Start.Add(more)
	three.Timeline.Turns[3].End = three.Timeline.Turns[3].End.Add(more)

	was, got := forecasts(held), forecasts(forecastOf(t, longer, models, seeds))
	if reflect.DeepEqual(got, was) {
		return
	}
	for _, name := range sortedNames(was) {
		if got[name] != was[name] {
			t.Errorf("%s forecast %v once the held-out window's conflict loop took two hours more, want %v: "+
				"the forecast drew the held-out window's own loop", name, got[name], was[name])
		}
	}
}

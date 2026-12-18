package fit

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// TestAForecastRunsNoSendBackRoundOfItsWindow proves R5's rule that a forecast takes the
// send-backs from the models fitted on the other windows and none from the window it holds
// out. ACME-1's record holds a review that asks for changes and the rework that follows it.
// The same window with that round taken out of the record (its two pieces of work, their turns
// and the move back) must give the same forecast: the round is an outcome of the held-out
// window, and the models alone decide whether a review sends the work back and how much rework
// follows.
func TestAForecastRunsNoSendBackRoundOfItsWindow(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	seeds := []uint64{1, 2, 3}
	was := forecasts(forecastOf(t, fixture(t, "three", "2001-03-07", 10), models, seeds))

	noRound := fixture(t, "three", "2001-03-07", 10)
	one := noRound.W.Issues["ACME-1"]
	// The record of ACME-1 is planning, implementing, a review that asks for changes,
	// implementing again, a review that approves, and merging (fixtureWindow). Its pieces 2 and
	// 3 are the send-back round.
	if len(one.Timeline.Segments) != 6 || one.Timeline.Segments[2].Outcome != "review_rejected" {
		t.Fatalf("the fixture's ACME-1 is not the six pieces with a review round this test reads: %+v",
			one.Timeline.Segments)
	}
	one.Timeline.Segments = slices.Delete(one.Timeline.Segments, 2, 4)
	one.Timeline.Turns = slices.Delete(one.Timeline.Turns, 2, 4)
	one.Timeline.Moves = slices.DeleteFunc(one.Timeline.Moves, func(move window.PhaseMove) bool {
		return move.Cause == "review_changes"
	})

	got := forecasts(forecastOf(t, noRound, models, seeds))
	if reflect.DeepEqual(got, was) {
		return
	}
	for _, name := range sortedNames(was) {
		if got[name] != was[name] {
			t.Errorf("%s forecast %v once the held-out window's review round was taken out of its record, want %v: "+
				"the forecast ran the window's own send-back round", name, got[name], was[name])
		}
	}
}

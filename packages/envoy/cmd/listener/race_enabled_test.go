//go:build race

package main

import "testing"

const raceEnabled = true

func orderSplits() []orderSplit { return nil }

func TestTheRelayCountsEveryOrderOfThreeCopiesWithNaksWithheldAnswersAndFailedPublishesPartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderCuts(t, threeCopyFailureCuts()[1:])
}

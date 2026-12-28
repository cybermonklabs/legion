//go:build !race

package main

import "testing"

func TestTheRelayCountsEveryOrderOfThreeCopiesUnderTwoFramesPartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopiesUnderTwoFramesScope().onlyLayouts(2, 7), 192_650)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesUnderTwoFramesPartThreeAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopiesUnderTwoFramesScope().onlyLayouts(1, 4), 164_150)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesUnderTwoFramesPartFourAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopiesUnderTwoFramesScope().onlyLayouts(3, 5), 167_700)
}

func TestTheRelayCountsEveryOrderOfThreeFirstHandlingCopiesUnderTwoFramesPartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeFirstHandlingCopiesUnderTwoFramesScope().onlyLayouts(2, 7), 192_650)
}

func TestTheRelayCountsEveryOrderOfThreeFirstHandlingCopiesUnderTwoFramesPartThreeAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeFirstHandlingCopiesUnderTwoFramesScope().onlyLayouts(1, 4), 181_160)
}

func TestTheRelayCountsEveryOrderOfThreeFirstHandlingCopiesUnderTwoFramesPartFourAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeFirstHandlingCopiesUnderTwoFramesScope().onlyLayouts(3, 5), 185_720)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, twoCopiesUnderOneFrameScope().onlyLayouts(1), 288_320)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartThreeAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, twoCopiesUnderOneFrameScope().onlyLayouts(2, 3), 267_830)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartFourAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, twoCopiesUnderOneFrameScope().onlyLayouts(4, 5), 273_030)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesWithNaksWithheldAnswersAndFailedPublishesPartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopyFailureScopes()[1], 147_200)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesWithNaksWithheldAnswersAndFailedPublishesPartThreeAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopyFailureScopes()[2], 130_300)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesWithNaksWithheldAnswersAndFailedPublishesPartFourAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopyFailureScopes()[3], 130_300)
}

func TestTheRelayCountsEveryOrderOfThreeCopiesWithNaksWithheldAnswersAndFailedPublishesPartFiveAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderScope(t, threeCopyFailureScopes()[4], 185_600)
}

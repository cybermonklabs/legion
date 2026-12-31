//go:build !race

package main

import "testing"

func orderSplits() []orderSplit {
	return []orderSplit{
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFrameAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartFiveAsTheOracleDoes,
		}, twoCopiesUnderOneFrameScope().onlyLayouts(0), 241_720},
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartTwoAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartSixAsTheOracleDoes,
		}, twoCopiesUnderOneFrameScope().onlyLayouts(1), 288_320},
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartThreeAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartSevenAsTheOracleDoes,
		}, twoCopiesUnderOneFrameScope().onlyLayouts(2, 3), 267_830},
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartFourAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartEightAsTheOracleDoes,
		}, twoCopiesUnderOneFrameScope().onlyLayouts(4, 5), 273_030},
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfAClientThatChangesAfterANoticeAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfAClientThatChangesAfterANoticePartTwoAsTheOracleDoes,
		}, changedClient(noticeLayouts(), nil, 2), 268_100},
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfAClientThatChangesAfterAProbeAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfAClientThatChangesAfterAProbePartTwoAsTheOracleDoes,
		}, changedClient(probeLayouts(), orderWithheldAnswers[:1], 2), 286_300},
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfItsOwnAcknowledgementsAtTheRecordsLimitAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfItsOwnAcknowledgementsAtTheRecordsLimitPartTwoAsTheOracleDoes,
		}, recordsLimitScope(3), 152_000},
	}
}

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
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartThreeAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartFourAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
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

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartFiveAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartSixAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartSevenAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfTwoCopiesUnderOneFramePartEightAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfAClientThatChangesAfterANoticePartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

func TestTheRelayCountsEveryOrderOfAClientThatChangesAfterAProbePartTwoAsTheOracleDoes(t *testing.T) {
	if testing.Short() {
		t.Skip("the original case checks the complete short scope")
	}
	t.Parallel()
	checkOrderPart(t)
}

//go:build testhooks

package streamkit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var HoldLegionIssueToSightForTest = HoldLegionIssueToSight

type LegionIssueStateForTest = LegionIssueState

type LegionIssueWaitingLineForTest = legionIssueWaitingLine

type LegionIssueWaitingOnForTest = legionIssueWaitingOn

var LiveRefusalForTest = LiveRefusal

const LiveSocketCredentialExpiredReasonForTest = liveSocketCredentialExpiredReason

type LiveStreamFrameFieldsForTest struct {
	Frame any
	From  *LiveSubscriptionStream
}

func NewLiveStreamFrameForTest(f LiveStreamFrameFieldsForTest) *LiveStreamFrame {
	return &LiveStreamFrame{frame: f.Frame, from: f.From}
}

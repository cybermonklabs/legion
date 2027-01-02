//go:build testhooks

package core

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CallerKindFactsBrowserLateOfForTest(v CallerKindFacts) bool { return v.BrowserLate }

var HoldLegionIssueToSightForTest = holdLegionIssueToSight

type LegionIssueStateForTest = legionIssueState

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

var ProjectKeptIssueKeysForTest = ProjectKeptIssueKeys

var ServerLookUpPersonalTokenForTest = (*Server).lookUpPersonalToken

var ServerRecordSessionTokenForTest = (*Server).recordSessionToken

var ServerRecordNamedSessionForTest = (*Server).recordNamedSession

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

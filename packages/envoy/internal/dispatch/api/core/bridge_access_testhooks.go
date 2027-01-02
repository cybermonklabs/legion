//go:build testhooks

package core

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AskReadersForTest = askReaders

const BlockedByMemberForTest = BlockedByMember

func CallerKindFactsBrowserLateOfForTest(v CallerKindFacts) bool { return v.BrowserLate }

var ErrCredentialExpiredForTest = ErrCredentialExpired

type ForeignChildOpenErrorForTest = ForeignChildOpenError

type ForeignChildOpenForTest = ForeignChildOpen

var HoldLegionIssueToSightForTest = holdLegionIssueToSight

type IssueWaitsInputFieldsForTest struct {
	Field    string
	Provided bool
	Targets  []string
}

type LegionIssueStateForTest = legionIssueState

type LegionIssueWaitingLineForTest = legionIssueWaitingLine

type LegionIssueWaitingOnForTest = legionIssueWaitingOn

var LiveRefusalForTest = LiveRefusal

const LiveSocketCredentialExpiredReasonForTest = liveSocketCredentialExpiredReason

const LiveSocketCheckUnansweredReasonForTest = liveSocketCheckUnansweredReason

type LiveStreamFrameFieldsForTest struct {
	Frame any
	From  *LiveSubscriptionStream
}

func NewIssueWaitsInputForTest(f IssueWaitsInputFieldsForTest) *IssueWaitsInput {
	return &IssueWaitsInput{Field: f.Field, Provided: f.Provided, Targets: f.Targets}
}

func NewLiveStreamFrameForTest(f LiveStreamFrameFieldsForTest) *LiveStreamFrame {
	return &LiveStreamFrame{frame: f.Frame, from: f.From}
}

func NewParentStatusConflictForTest(f ParentStatusConflictFieldsForTest) *ParentStatusConflict {
	return &ParentStatusConflict{Issues: f.Issues}
}

func NewParentStatusConflictIssueForTest(f ParentStatusConflictIssueFieldsForTest) *ParentStatusConflictIssue {
	return &ParentStatusConflictIssue{Key: f.Key, Relation: f.Relation, Status: f.Status, Title: f.Title, Of: f.Of, Reason: f.Reason}
}

type ParentStatusConflictBodyForTest = ParentStatusConflictBody

var ParentStatusConflictBodyForTest2 = (*ParentStatusConflict).Body

type ParentStatusConflictFieldsForTest struct {
	Issues []ParentStatusConflictIssue
}

type ParentStatusConflictIssueFieldsForTest struct {
	Key      string
	Relation string
	Status   string
	Title    string
	Of       string
	Reason   string
}

type ParentStatusConflictIssueForTest = ParentStatusConflictIssue

var ProjectKeptIssueKeysForTest = ProjectKeptIssueKeys

const RelationParentForTest = RelationParent

func RuleCallerSessionForTest(v *RuleCaller) string { return v.Session }

var ServiceTokenClaimsTokenIDForTest = serviceTokenClaims.tokenID

var ServerLookUpPersonalTokenForTest = (*Server).lookUpPersonalToken

var ServerRecordSessionTokenForTest = (*Server).recordSessionToken

var ServerRecordNamedSessionForTest = (*Server).recordNamedSession

var SpecFormAnswerForForTest = SpecFormAnswerFor

type SpecFormListForTest = SpecFormList

var SpecFormRefusalHeldToForTest = (*specFormRefusal).heldTo

var SpecFormResultSummaryForForTest = specFormResult.SummaryFor

var VerifyServiceTokenForTest = verifyServiceToken

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

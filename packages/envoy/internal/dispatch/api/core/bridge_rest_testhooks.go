//go:build testhooks

package core

import (
	pgx "github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ChildEventIssueKeyPatternForTest = childEventIssueKeyPattern

var EventPageForTest = EventPage

var GitHubCommitRefForTest = gitHubCommitRef

type GoingRouteMutationForTest = GoingRouteMutation

var InboxCountRowWaitsOnForTest = InboxCountRow.WaitsOn

var LockProvenSessionsSharedForTest = lockProvenSessionsShared

var LockSpecTermsForTest = lockSpecTerms

const MarksBesideTheInboxForTest = MarksBesideTheInbox

func NewOpenApprovalRequestForTest(f OpenApprovalRequestFieldsForTest) *OpenApprovalRequest {
	return &OpenApprovalRequest{author: f.Author, id: f.Id, waitingOn: f.WaitingOn}
}

var OpenApprovalAsksAtCutStatementForTest = openApprovalAsksAtCutStatement

var OpenApprovalAsksStatementForTest = openApprovalAsksStatement

func OpenApprovalRequestAskedForTest(v *OpenApprovalRequest) *[]model.AskApprovalDocument {
	return &v.asked
}

func OpenApprovalRequestDocumentsForTest(v *OpenApprovalRequest) *[]model.AskApprovalDocument {
	return &v.documents
}

func OpenApprovalRequestDocumentsUnknownForTest(v *OpenApprovalRequest) bool {
	return v.documentsUnknown
}

type OpenApprovalRequestFieldsForTest struct {
	Author    model.Actor
	Id        string
	WaitingOn string
}

type OpenApprovalRequestForTest = OpenApprovalRequest

func OpenApprovalRequestIdForTest(v *OpenApprovalRequest) string { return v.id }

func OpenApprovalRequestWaitingOnForTest(v *OpenApprovalRequest) string { return v.waitingOn }

var ParseEventListOptionsForTest = ParseEventListOptions

type PersonMarksLockForTest = personMarksLock

type ProjectResolverForTest = ProjectResolver

var ProofStoreFaultForTest = proofStoreFault

var ReadJSONBodyForTest = ReadJSONBody

var RouteRowPolicyForTest = RouteRow.policy

func RuleCallerViewerForTest(v *RuleCaller) model.Viewer { return v.Viewer }

var ScanOpenApprovalRequestsForTest = scanOpenApprovalRequests

var SocketRouteForTest = SocketRoute

type StatusChangeRefusalForTest = StatusChangeRefusal

type TestHookCallForTest = TestHookCall

var TestHookFanoutHeardForTest = (*TestHookFanout).heard

var TestHookFanoutUnansweredForTest = (*TestHookFanout).unanswered

type TestHookPartsForTest = TestHookParts

const TestHookTimeoutForTest = testHookTimeout

type TestHookWaitForTest = TestHookWait

const TestHooksChannelForTest = TestHooksChannel

var UnaddressedForTest = Unaddressed

var UnreadDirectRepliesCTEForTest = UnreadDirectRepliesCTE("")

var UnreadDirectRepliesCTEOfForTest = UnreadDirectRepliesCTE

type WriteConflictHookForTest = WriteConflictHook

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ErrSweepCutoffForTest = ErrSweepCutoff

var OwnTimeErrorForTest = func(err error) error { return ownTimeError{err} }

type SettlementTxFieldsForTest struct {
	Tx     pgx.Tx
	Cutoff SweepCutoff
}

const SweepCutOffLineForTest = sweepCutOffLine

var SweepPassErrorForTest = SweepPassError

var WithSweepCutoffForTest = WithSweepCutoff

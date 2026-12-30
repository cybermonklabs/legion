//go:build testhooks

package core

import (
	"container/list"

	"sync"

	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentFactsStatementForTest = agentFactsStatement

const AgentTokenUseForTest = agentTokenUse

var AllowedProjectLoginForTest = AllowedProjectLogin

const AskReadersForTest = askReaders

const AuthBrokerTokenForTest = authBrokerToken

const AuthCookieForTest = authCookie

type AuthCredentialForTest = authCredential

const AuthHeaderForTest = authHeader

const AuthIAPForTest = authIAP

const AuthNoneForTest = authNone

const AuthPersonalTokenForTest = authPersonalToken

const AuthServiceTokenForTest = authServiceToken

const AuthSharedTokenForTest = authSharedToken

func AuthTimeCredentialForTest(v *AuthTime) authCredential { return v.credential }

type AuthTimeFieldsForTest struct {
	Seconds *metrics.Histogram
}

type AuthTimeForTest = AuthTime

type AuthTimeKeyForTest = AuthTimeKey

func AuthTimeMuForTest(v *AuthTime) *sync.Mutex { return &v.mu }

var AuthTimeNameForTest = (*AuthTime).Name

var AuthTimeObserveForTest = (*AuthTime).Observe

func AuthTimeOpenForTest(v *AuthTime) int { return v.open }

func AuthTimeSpentForTest(v *AuthTime) time.Duration { return v.spent }

var AuthTimeStartForTest = (*AuthTime).Start

var AuthTimeStopForTest = (*AuthTime).Stop

const BlockedByMemberForTest = blockedByMember

type BrokerSocketKeptForTest = BrokerSocketKept

var BrokerSocketKeptGetForTest = (*BrokerSocketKept).Get

type BrokerSocketKeptKeyForTest = BrokerSocketKeptKey

func CallerKindFactsBrowserLateOfForTest(v CallerKindFacts) bool { return v.BrowserLate }

func CallerKindFactsNoCredentialOfForTest(v CallerKindFacts) bool { return v.NoCredential }

type ClaimAnswerForTest = ClaimAnswer

const CredentialSharedTokenForTest = credentialSharedToken

const CredentialSignInForTest = CredentialSignIn

var CurrentSessionMoveForTest = CurrentSessionMove

var ErrCredentialExpiredForTest = ErrCredentialExpired

var EveryProjectStatementForTest = everyProjectStatement

type ForeignChildOpenErrorForTest = ForeignChildOpenError

type ForeignChildOpenForTest = foreignChildOpen

var GitHubSnippetFilesInitForTest = (*GitHubSnippetFiles).init

var HoldLegionIssueToSightForTest = holdLegionIssueToSight

type IssueWaitsInputFieldsForTest struct {
	Field    string
	Provided bool
	Targets  []string
}

var LazyViewerHidesNothingForTest = (*LazyViewer).hidesNothing

var LazyViewerRecordLatestForTest = (*LazyViewer).recordLatest

type LegionIssueStateForTest = legionIssueState

type LegionIssueWaitingLineForTest = legionIssueWaitingLine

type LegionIssueWaitingOnForTest = legionIssueWaitingOn

var ListAnswerSightForTest = ListAnswerSight

var LiveRefusalForTest = LiveRefusal

const LiveSocketCredentialExpiredReasonForTest = liveSocketCredentialExpiredReason

type LiveStreamFrameFieldsForTest struct {
	Frame any
	From  *LiveSubscriptionStream
}

var LoggedLostReadersForTest = &loggedLostReaders

type LoneCRWarnerFieldsForTest struct {
	Callers *auth.CallerLog
	Clock   clock.Clock
}

type MountFieldsForTest struct {
	Route *ApiRoute
}

type MountKeyForTest = MountKey

func NewAuthTimeForTest(f AuthTimeFieldsForTest) *AuthTime {
	return &AuthTime{Seconds: f.Seconds}
}

func NewIssueWaitsInputForTest(f IssueWaitsInputFieldsForTest) *IssueWaitsInput {
	return &IssueWaitsInput{field: f.Field, Provided: f.Provided, targets: f.Targets}
}

var NewLensForTest = NewLens

func NewLiveStreamFrameForTest(f LiveStreamFrameFieldsForTest) *LiveStreamFrame {
	return &LiveStreamFrame{frame: f.Frame, from: f.From}
}

func NewMountForTest(f MountFieldsForTest) *Mount {
	return &Mount{Route: f.Route}
}

func NewParentStatusConflictForTest(f ParentStatusConflictFieldsForTest) *ParentStatusConflict {
	return &ParentStatusConflict{issues: f.Issues}
}

func NewParentStatusConflictIssueForTest(f ParentStatusConflictIssueFieldsForTest) *parentStatusConflictIssue {
	return &parentStatusConflictIssue{Key: f.Key, Relation: f.Relation, Status: f.Status, Title: f.Title, of: f.Of, reason: f.Reason}
}

func NewRefusedBatchForTest(f RefusedBatchFieldsForTest) *RefusedBatch {
	return &RefusedBatch{Err: f.Err}
}

type ParentStatusConflictBodyForTest = ParentStatusConflictBody

var ParentStatusConflictBodyForTest2 = (*ParentStatusConflict).Body

type ParentStatusConflictFieldsForTest struct {
	Issues []parentStatusConflictIssue
}

type ParentStatusConflictIssueFieldsForTest struct {
	Key      string
	Relation string
	Status   string
	Title    string
	Of       string
	Reason   string
}

type ParentStatusConflictIssueForTest = parentStatusConflictIssue

var ProjectKeptIssueKeysForTest = ProjectKeptIssueKeys

const ProjectPathSessionForTest = ProjectPathSessionForAPI

var ProjectSeenForTest = ProjectSeen

var ReadCreateParentForTest = readCreateParent

var ReadNoHistoryForTest = ReadNoHistory

func RecordSnapshotViewerForTest(gate *LazyViewer, viewer model.Viewer) {
	(&LazyViewer{Caller: gate.Caller, Viewer: viewer, latest: gate.latest}).recordLatest()
}

var ReferenceSeenForTest = ReferenceSeen

type RefusedBatchFieldsForTest struct {
	Err error
}

const RelationParentForTest = relationParent

func ResolveLazyViewerForTest(gate *LazyViewer, viewer model.Viewer) {
	gate.once.Do(func() {
		gate.Viewer = viewer
		gate.Read.Store(true)
	})
}

var RestrictedPersonViewerForTest = RestrictedPersonViewer

type RouteAnswerForTest = RouteAnswer

func RuleCallerSessionForTest(v *RuleCaller) string { return v.Session }

const SearchFallbackKeywordForTest = searchFallbackKeyword

var SeenDescendantsForTest = seenDescendants

var ServerRecordSessionTokenForTest = (*Server).recordSessionToken

var ServiceTokenClaimsTokenIDForTest = serviceTokenClaims.tokenID

const SessionFillEndedStatementForTest = sessionFillEndedStatement

const SessionIsStoredStatementForTest = sessionIsStoredStatement

func SessionMoveCurrentSandboxForTest(v *sessionMoveCurrent) string { return v.Sandbox }

type SessionRecordsForTest = sessionRecords

func SessionRecordsItemsForTest(v *sessionRecords) map[string]*list.Element { return v.items }

const SessionRecordsLimitForTest = sessionRecordsLimit

var SessionRecordsMissForTest = (*sessionRecords).miss

const SessionUseTimeoutForTest = sessionUseTimeout

var MissedRecordReasonForTest = missedRecordReason

var ServerRecordNamedSessionForTest = (*Server).recordNamedSession

func SessionRecordsMuForTest(v *sessionRecords) *sync.Mutex { return &v.mu }

func SessionRecordsOrderForTest(v *sessionRecords) *list.List { return &v.order }

var SessionRecordsRememberForTest = (*sessionRecords).remember

type SightClassForTest = SightClassForAPI

const SightDeploymentForTest = SightDeploymentForAPI

const SightOwnForTest = SightOwnForAPI

func SightRowNounForTest(v *sightRow) string { return v.noun }

func SightRowValueForTest(v *sightRow) string { return v.value }

const SightUntilPrivateForTest = SightUntilPrivateForAPI

var SpecFormAnswerForForTest = SpecFormAnswerFor

type SpecFormListForTest = SpecFormList

var SpecFormRefusalHeldToForTest = (*specFormRefusal).heldTo

var SpecFormResultSummaryForForTest = specFormResult.SummaryFor

var StoredSessionsStatementForTest = storedSessionsStatement

var ValidateIssueParentForTest = validateIssueParent

var VerifyServiceTokenForTest = verifyServiceToken

var WithAnswerViewerForTest = withAnswerViewer

var WriteBlockedByForTest = writeBlockedBy

var WriteListAnswerBytesForTest = writeListAnswerBytes

type WriteScopeForTest = writeScope

//go:build testhooks

package api

import (
	"container/list"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentTokenUseForTest = agentTokenUse

const AskReadersForTest = askReaders

const AuthBrokerTokenForTest = authBrokerToken

const AuthCookieForTest = authCookie

type AuthCredentialForTest = authCredential

const AuthHeaderForTest = authHeader

const AuthIAPForTest = authIAP

const AuthNoneForTest = authNone

const AuthPersonalTokenForTest = authPersonalToken

const AuthSecondsMetricForTest = authSecondsMetric

const AuthServiceTokenForTest = authServiceToken

const AuthSharedTokenForTest = authSharedToken

func AuthTimeCredentialForTest(v *authTime) authCredential { return v.credential }

type AuthTimeFieldsForTest struct {
	Seconds *metrics.Histogram
}

type AuthTimeForTest = authTime

type AuthTimeKeyForTest = authTimeKey

func AuthTimeMuForTest(v *authTime) *sync.Mutex { return &v.mu }

var AuthTimeNameForTest = (*authTime).name

var AuthTimeObserveForTest = (*authTime).observe

func AuthTimeOpenForTest(v *authTime) int { return v.open }

func AuthTimeSpentForTest(v *authTime) time.Duration { return v.spent }

var AuthTimeStartForTest = (*authTime).start

var AuthTimeStopForTest = (*authTime).stop

const BlockedByMemberForTest = blockedByMember

type BrokerSocketKeptForTest = brokerSocketKept

var BrokerSocketKeptGetForTest = (*brokerSocketKept).get

type BrokerSocketKeptKeyForTest = brokerSocketKeptKey

func CallerKindFactsBrowserLateOfForTest(v callerKindFacts) bool { return v.browserLate }

func CallerKindFactsNoCredentialOfForTest(v callerKindFacts) bool { return v.noCredential }

var CheckStatesSettlerRunForTest = (*checkStatesSettler).run

type ClaimAnswerForTest = claimAnswer

const CredentialSharedTokenForTest = credentialSharedToken

const CredentialSignInForTest = credentialSignIn

var CurrentSessionMoveForTest = currentSessionMove

func DocumentSocketReaderActorForTest(v *documentSocketReader) model.Actor { return v.actor }

type DocumentSocketReaderForTest = documentSocketReader

type DocumentSocketReaderKeyForTest = documentSocketReaderKey

var ErrCredentialExpiredForTest = errCredentialExpired

type ForeignChildOpenForTest = foreignChildOpen

var GitHubSnippetFilesInitForTest = (*gitHubSnippetFiles).init

var HidesPathTargetForTest = hidesPathTarget

var HoldLegionIssueToSightForTest = holdLegionIssueToSight

type IssueWaitsInputFieldsForTest struct {
	Field    string
	Provided bool
	Targets  []string
}

type LegionIssueStateForTest = legionIssueState

type LegionIssueWaitingLineForTest = legionIssueWaitingLine

type LegionIssueWaitingOnForTest = legionIssueWaitingOn

var ListAnswerSightForTest = listAnswerSight

var LiveRefusalForTest = liveRefusal

const LiveSocketCredentialExpiredReasonForTest = liveSocketCredentialExpiredReason

type LiveStreamFrameFieldsForTest struct {
	Frame any
	From  *liveSubscriptionStream
}

var LoadCommentDeliveryForTest = loadCommentDelivery

var LoggedLostReadersForTest = &loggedLostReaders

type LoneCRWarnerFieldsForTest struct {
	Callers *auth.CallerLog
	Clock   clock.Clock
}

const MaxTokenProjectsForTest = maxTokenProjects

const MeInboxChunkEntriesForTest = meInboxChunkEntries

type MeInboxCountsForTest = meInboxCounts

type MeInboxEntryForTest = meInboxEntry

type MeInboxPriorityRankForTest = meInboxPriorityRank

var MountedPolicyForTest = mountedPolicy

func NewAuthTimeForTest(f AuthTimeFieldsForTest) *authTime {
	return &authTime{seconds: f.Seconds}
}

func NewIssueWaitsInputForTest(f IssueWaitsInputFieldsForTest) *issueWaitsInput {
	return &issueWaitsInput{field: f.Field, provided: f.Provided, targets: f.Targets}
}

var NewLensForTest = newLens

func NewLiveStreamFrameForTest(f LiveStreamFrameFieldsForTest) *liveStreamFrame {
	return &liveStreamFrame{frame: f.Frame, from: f.From}
}

func NewLoneCRWarnerForTest(f LoneCRWarnerFieldsForTest) *loneCRWarner {
	return &loneCRWarner{callers: f.Callers, clock: f.Clock}
}

func NewParentStatusConflictForTest(f ParentStatusConflictFieldsForTest) *parentStatusConflict {
	return &parentStatusConflict{issues: f.Issues}
}

func NewParentStatusConflictIssueForTest(f ParentStatusConflictIssueFieldsForTest) *parentStatusConflictIssue {
	return &parentStatusConflictIssue{Key: f.Key, Relation: f.Relation, Status: f.Status, Title: f.Title, of: f.Of, reason: f.Reason}
}

type ParentStatusConflictBodyForTest = parentStatusConflictBody

var ParentStatusConflictBodyForTest2 = (*parentStatusConflict).body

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

var PointerEndForTest = pointerEnd

type PremortemCheckForTest = premortemCheck

func PremortemCheckNodeOfForTest(v premortemCheck) model.GraphNode { return v.node }

var PremortemChecksForTest = premortemChecks

const ProjectPathSessionForTest = projectPathSession

var ProjectSeenForTest = projectSeen

type ProjectV2ForTest = projectV2

var ReadCreateParentForTest = readCreateParent

var ReadNoHistoryForTest = readNoHistory

var ReferenceSeenForTest = referenceSeen

var RefuseRetractionOfUncoveredCheckForTest = refuseRetractionOfUncoveredCheck

var RefuseUncoveredCheckForTest = refuseUncoveredCheck

var RegisterAuthSecondsForTest = registerAuthSeconds

const RelationParentForTest = relationParent

var RestrictedPersonViewerForTest = restrictedPersonViewer

var RouteFactsOfForTest = routeFactsOf

const SearchFallbackKeywordForTest = searchFallbackKeyword

var SeenDescendantsForTest = seenDescendants

var ServerAgentOpenAskCountsForTest = (*server).agentOpenAskCounts

var ServerAllowedProjectLoginForTest = (*server).allowedProjectLogin

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.betweenPersonPageReads }

var ServerChangeIssueStatusForTest = (*server).changeIssueStatus

var ServerDecideBrokerTokenForTest = (*server).decideBrokerToken

var ServerDocumentSocketStillReadsRoomForTest = (*server).documentSocketStillReadsRoom

var ServerDrainBeforeAnswerForTest = (*server).drainBeforeAnswer

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.liveChecksAwaitingUpgrade
}

func ServerLoneCRCallersForTest(v *server) *auth.CallerLog { return &v.loneCRCallers }

var ServerRecordSessionTokenForTest = (*server).recordSessionToken

var ServerRefuseLimitedTokenForTest = (*server).refuseLimitedToken

func ServerSearchLogKeyForTest(v *server) []byte { return v.searchLogKey }

func ServerSessionRecordsForTest(v *server) *sessionRecords { return &v.sessionRecords }

var ServerSignInLoginForTest = (*server).signInLogin

var ServerTimeAuthForTest = (*server).timeAuth

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteMeInboxForTest = (*server).writeMeInbox

var ServerWriteRecipientsForTest = (*server).writeRecipients

var ServiceTokenClaimsTokenIDForTest = serviceTokenClaims.tokenID

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveConsumedForTest = sessionMoveConsumed

func SessionMoveCurrentSandboxForTest(v *sessionMoveCurrent) string { return v.sandbox }

type SessionRecordsForTest = sessionRecords

var SessionRecordsForgetForTest = (*sessionRecords).forget

func SessionRecordsItemsForTest(v *sessionRecords) map[string]*list.Element { return v.items }

const SessionRecordsLimitForTest = sessionRecordsLimit

func SessionRecordsMuForTest(v *sessionRecords) *sync.Mutex { return &v.mu }

func SessionRecordsOrderForTest(v *sessionRecords) *list.List { return &v.order }

var SessionRecordsRememberForTest = (*sessionRecords).remember

type SightClassForTest = sightClass

var SightClassRefusalsForTest = sightClassRefusals

const SightDeploymentForTest = sightDeployment

const SightOwnForTest = sightOwn

func SightRowValueForTest(v *sightRow) string { return v.value }

const SightUnsetForTest = sightUnset

const SightUntilPrivateForTest = sightUntilPrivate

var SpecFormAnswerForForTest = specFormAnswerFor

type SpecFormListForTest = specFormList

var SpecFormRefusalHeldToForTest = (*specFormRefusal).heldTo

var SpecFormResultSummaryForForTest = specFormResult.summaryFor

const StoredFilePickerUploadForTest = storedFilePickerUpload

const TextNotFoundMessageForTest = textNotFoundMessage

var TokenScopesForTest = tokenScopes

var ValidateIssueParentForTest = validateIssueParent

var VaryOnDisplayTreesForTest = varyOnDisplayTrees

var VerifyServiceTokenForTest = verifyServiceToken

var WithDocumentSocketCallerForTest = withDocumentSocketCaller

var WriteBlockedByForTest = writeBlockedBy

type WriteScopeForTest = writeScope

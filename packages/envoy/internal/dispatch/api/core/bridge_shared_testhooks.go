//go:build testhooks

package core

import (
	"bytes"
	"context"
	"encoding/json"

	"net/http"
	"net/url"
	"sync"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AdmittedCallerKeyForTest = admittedCallerKey

const AdviceBoundForTest = adviceBound

const AgentTokenUseForTest = agentTokenUse

const SessionUseBeginForTest = "begin isolation level read committed; " + sessionUseSettings

type AmbiguousIDErrorForTest = ambiguousIDError

const AnyAdvancesFilterForTest = AnyAdvancesFilter

var ApiRegistryForTest = apiRegistry

func ApiRouteColumnsForTest(v *ApiRoute) bool { return v.Columns }

var ApiRouteDecodedForTest = ApiRoute.Decoded

type ApiRouteFieldsForTest struct {
	Successor Successor
	Version   ApiVersion
	Columns   bool
	Ref       RouteRef
	RouteRow  RouteRow
}

type ApiRouteForTest = ApiRoute

var ApiRouteKeyedForTest = ApiRoute.Keyed

var ApiRoutePolicyForTest = ApiRoute.Policy

func ApiRouteRefForTest(v *ApiRoute) *RouteRef { return &v.Ref }

var ApiRouteRefusalFormForTest = ApiRoute.RefusalFormForAPI

func ApiRouteRouteRowForTest(v *ApiRoute) RouteRow { return v.RouteRow }

var ApiRouteShapeForTest = ApiRoute.ShapeForAPI

var ApiRouteV2BoundForTest = ApiRoute.v2Bound

const ApiV1ForTest = ApiV1

const ApiV2ForTest = ApiV2

type ApiVersionForTest = ApiVersion

var AppendSearchOriginsForTest = appendSearchOrigins

const ArtifactByIDStatementForTest = ArtifactByIDStatement

var ArtifactMetadataForTest = ArtifactMetadata

type ArtifactReadForTest = ArtifactRead

type ArtifactTextForTest = ArtifactText

type ArtifactUploadResponseForTest = ArtifactUploadResponse

type ArtifactV2ForTest = ArtifactV2

type ArtifactVersionTextForTest = ArtifactVersionText

const AsOfAnswersForTest = AsOfAnswersForAPI

const AsOfNoHistoryForTest = AsOfNoHistoryForAPI

const AsOfParameterForTest = AsOfParameter

var AskRewriteBoundForTest = AskRewriteBound

type AsksWaitingCountForTest = AsksWaitingCount

const AuthBrokerTokenForTest = authBrokerToken

const AuthCookieForTest = authCookie

type AuthCredentialForTest = authCredential

const AuthIAPForTest = authIAP

const AuthNoneForTest = authNone

const AuthPersonalTokenForTest = authPersonalToken

const AuthServiceTokenForTest = authServiceToken

const AuthSharedTokenForTest = authSharedToken

func AuthTimeCredentialForTest(v *AuthTime) authCredential { return v.credential }

type AuthTimeForTest = AuthTime

type AuthTimeKeyForTest = AuthTimeKey

func AuthTimeMuForTest(v *AuthTime) *sync.Mutex { return &v.mu }

func AuthTimeObservedForTest(v *AuthTime) bool { return v.observed }

var AuthTimeOfForTest = AuthTimeOf

func AuthTimeOpenForTest(v *AuthTime) int { return v.open }

func AuthTimeSpentForTest(v *AuthTime) time.Duration { return v.spent }

type AuthorityRuleForTest = AuthorityRuleForAPI

type AuthorityWhereForTest = AuthorityWhereForAPI

const BodyJSONForTest = BodyJSONForAPI

const BodyKindUnionForTest = BodyKindUnionForAPI

const BodyStateUnionForTest = BodyStateUnionForAPI

const BodyUploadForTest = BodyUploadForAPI

type BroadcastExclusionForTest = BroadcastExclusion

type BroadcastRecoveryForTest = BroadcastRecovery

var BrokerAccountRefusalsForTest = brokerAccountRefusals

type BrokerCallForTest = BrokerCall

var BrokerFixedMessagesForTest = BrokerFixedMessages

var BrokerLookupCallForTest = BrokerLookupCall

type BrokerRefusalV2ForTest = BrokerRefusalV2

const CallerAccessAccountForTest = CallerAccessAccountForAPI

const CallerAdminApproveForTest = CallerAdminApproveForAPI

const CallerAdminForTest = CallerAdminForAPI

const CallerBearerForTest = CallerBearerForAPI

const CallerBoxSessionForTest = CallerBoxSessionForAPI

const CallerBrowserForTest = CallerBrowserForAPI

const CallerBrowserSignInForTest = CallerBrowserSignInForAPI

const CallerExclusionRosterReaderForTest = CallerExclusionRosterReaderForAPI

const CallerFollowerForTest = CallerFollowerForAPI

const CallerIssuePlanForTest = CallerIssuePlanForAPI

var CallerKindFactsOfForTest = CallerKindFactsOf

func CallerKindFactsRefusesForTest(v *CallerKindFacts) CallerRefusal { return v.Refuses }

func CallerKindFactsRefusesUnlistedForTest(v *CallerKindFacts) bool { return v.RefusesUnlisted }

type CallerKindForTest = CallerKind

const CallerFenceRaiserForTest = CallerFenceRaiserForAPI

const CallerLegionDaemonForTest = CallerLegionDaemonForAPI

const CallerNamedSessionForTest = CallerNamedSessionForAPI

const CallerNoneForTest = CallerNoneForAPI

const CallerNoticeDaemonForTest = CallerNoticeDaemonForAPI

const CallerOwnSessionForTest = CallerOwnSessionForAPI

const CallerPersonApproveForTest = CallerPersonApproveForAPI

const CallerPersonForTest = CallerPersonForAPI

const CallerPersonalCredentialForTest = CallerPersonalCredentialForAPI

const CallerPrivacyStoreForTest = CallerPrivacyStoreForAPI

const CallerProjectDaemonForTest = CallerProjectDaemonForAPI

const CallerProjectRepositoryReaderForTest = CallerProjectRepositoryReaderForAPI

const CallerProvenSessionForTest = CallerProvenSessionForAPI

const CallerReportDaemonForTest = CallerReportDaemonForAPI

const CallerReportSessionForTest = CallerReportSessionForAPI

const CallerResultsTokenForTest = CallerResultsTokenForAPI

const CallerRoleHolderDaemonForTest = CallerRoleHolderDaemonForAPI

type CallerRuleForTest = CallerRule

var CallerRuleRefusalCodeForTest = CallerRuleRefusalCode

const CallerServiceAloneForTest = CallerServiceAloneForAPI

const CallerSessionMoveConsumerForTest = CallerSessionMoveConsumerForAPI

const CallerSettingsOrControllerForTest = CallerSettingsOrControllerForAPI

const CallerSignedInForTest = CallerSignedInForAPI

const CallerStepWriterForTest = CallerStepWriterForAPI

const CallerUnscopedForTest = CallerUnscopedForAPI

const CallerWorkflowWaitSessionForTest = CallerWorkflowWaitSessionForAPI

type CapabilityStepAnswerForTest = CapabilityStepAnswer

type CheckStateHeadFieldsForTest struct {
	Checks       []displaymodel.CheckBlock
	CiMap        cichecks.Map
	PullRequests []checkStatePullRequest
	Repo         string
	Sha          string
}

type CheckStatePullRequestFieldsForTest struct {
	IsFormer  bool
	Number    int
	RowRepo   string
	WholeRead string
}

type CheckStatePullRequestForTest = checkStatePullRequest

type CheckStateSubjectFieldsForTest struct {
	Head         string
	PullRequests []checkStatePullRequest
	Repo         string
}

func CheckStateSubjectHeadForTest(v *CheckStateSubject) string { return v.Head }

func CheckStateSubjectPullRequestsForTest(v *CheckStateSubject) []checkStatePullRequest {
	return v.PullRequests
}

func CheckStateSubjectRepoForTest(v *CheckStateSubject) string { return v.Repo }

func CheckStatesHooksAfterComputeForTest(v *CheckStatesHooks) *func(issue string) {
	return &v.AfterCompute
}

type CheckStatesHooksForTest = CheckStatesHooks

type CheckStatesScheduleFieldsForTest struct {
	Batch    int
	MinGap   time.Duration
	Part     int
	Retry    time.Duration
	RetryMax time.Duration
	Rounds   int
}

func CheckStatesSchedulePartForTest(v *CheckStatesSchedule) *int { return &v.Part }

func CheckStatesScheduleRetryForTest(v *CheckStatesSchedule) *time.Duration { return &v.Retry }

func CheckStatesScheduleRoundsForTest(v *CheckStatesSchedule) *int { return &v.Rounds }

const CiCaseNotCompletedForTest = ciCaseNotCompleted

const CiPassAbandonedForTest = ciPassAbandoned

const CiPassRunningForTest = ciPassRunning

const CiReconcileLeaseForTest = CiReconcileLease

const CiSupersededFailureForTest = ciSupersededFailure

const CloseOutcomeClosedForTest = closeOutcomeClosed

const CloseOutcomeRefusedForTest = closeOutcomeRefused

type CommentInputForTest = CommentInput

type CommentReadForTest = CommentRead

const CommentRowQueryForTest = CommentRowQuery

func CommentStoreWriteWrittenForTest(v *CommentStoreWrite) graphstore.Uncaused { return v.Written }

var CommentStoredForTest = CommentStored

type ComponentsInputForTest = componentsInput

const CompressedEncodingForTest = CompressedEncoding

const CompressibleMinimumForTest = CompressibleMinimum

const ControllerRuleForTest = ControllerRuleForAPI

var CountAuthorFirstForTest = countAuthorFirst

type GoingRouteMutationFieldsForTest struct {
	Following *bool
	Item      string
	Keep      func(context.Context, pgx.Tx, GoingKept) error
	Sequence  *int
	Session   string
}

func NewGoingRouteMutationForTest(f GoingRouteMutationFieldsForTest) *GoingRouteMutation {
	return &GoingRouteMutation{following: f.Following, Item: f.Item, Keep: f.Keep, Sequence: f.Sequence, session: f.Session}
}

const SearchNobodysItemForTest = searchNobodysItem

func SearchBM25AuthorCountForTest(count string) string {
	return searchBM25AuthorCount(count, searchBM25ReadParams(searchSince))
}

var CountBM25ForTest = countBM25

var CurrentSessionMoveForTest = CurrentSessionMove

var CutTextForTest = CutText

var DeclaredRouteForTest = declaredRoute

var DecodeNodeAddressForTest = DecodeNodeAddress

const DefaultListLimitForTest = DefaultListLimitForAPI

const DefaultStreamHeartbeatForTest = DefaultStreamHeartbeat

type DefinitionAgentForTest = DefinitionAgent

const DefinitionAgentNoneForTest = DefinitionAgentNone

const DefinitionAgentWaitingForTest = DefinitionAgentWaiting

const DefinitionDefiningForTest = DefinitionDefining

type DefinitionReadForTest = DefinitionRead

var DelegationRefusalForTest = DelegationRefusal

const DeliveryCauseChangeForTest = deliveryCauseChange

type DeliveryFreshnessHeardForTest = deliveryFreshnessHeard

func DeliveryFreshnessHeardLastErrorForTest(v *deliveryFreshnessHeard) *string { return v.lastError }

func DeliveryFreshnessHeardLastEventAtForTest(v *deliveryFreshnessHeard) *time.Time {
	return v.lastEventAt
}

func DeliveryFreshnessHeardLastReconcileAtForTest(v *deliveryFreshnessHeard) *time.Time {
	return v.lastReconcileAt
}

func DeliveryFreshnessHeardUnfetchableForTest(v *deliveryFreshnessHeard) int {
	return v.unfetchable.count
}

var DeliveryHubCatchUpNowForTest = (*DeliveryHub).catchUpNow

func DeliveryHubClockForTest(v *DeliveryHub) *HubClock { return &v.Clock }

type DeliveryHubForTest = DeliveryHub

func DeliveryHubGenerationForTest(v *DeliveryHub) *hubGeneration { return v.generation }

func DeliveryHubMuForTest(v *DeliveryHub) *sync.Mutex { return &v.mu }

func DeliveryHubNoteCauseForTest(v *deliveryHubNote) string { return v.cause }

func DeliveryHubNoteEventIDForTest(v *deliveryHubNote) int64 { return v.eventID }

type DeliveryHubNoteForTest = deliveryHubNote

func DeliveryHubNoteViewForTest(v *deliveryHubNote) string { return v.view }

func DeliveryHubNoteWhatForTest(v *deliveryHubNote) string { return v.what }

func DeliveryHubObserveForTest(v *DeliveryHub) *func(deliveryHubNote) { return &v.hooks.observe }

func DeliveryLiveClassesListsForTest(v *deliveryLiveClasses) []string { return v.lists }

func DeliveryLiveClassesOutForTest(v *deliveryLiveClasses) []string { return v.out }

func DeliveryLiveClassesReadOfForTest(v deliveryLiveClasses) func(h *DeliveryHub, ctx context.Context, spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any, error) {
	return v.read
}

func DeliveryLiveClassesWholeForTest(v *deliveryLiveClasses) map[string][]string { return v.whole }

func DeliveryLiveEncodedBodyForTest(v *deliveryLiveEncoded) json.RawMessage { return v.body }

type DeliveryLiveEncodedForTest = deliveryLiveEncoded

func DeliveryLiveEncodedKindForTest(v *deliveryLiveEncoded) string { return v.kind }

var DeliveryLiveItemIDForTest = deliveryLiveItemID

var DeliveryLiveKindsForTest = DeliveryLiveKinds

const DeliveryLiveMeasuresForTest = deliveryLiveMeasures

const DeliveryLivePipelineForTest = deliveryLivePipeline

func DeliveryLiveSpecAtForTest(v *deliveryLiveSpec) **time.Time { return &v.at }

var DeliveryLiveSpecClassesForTest = deliveryLiveSpec.classes

type DeliveryLiveSpecFieldsForTest struct {
	At      *time.Time
	From    time.Time
	Issue   string
	Kind    string
	Preset  int
	Project string
	Query   url.Values
	To      time.Time
}

func DeliveryLiveSpecFromForTest(v *deliveryLiveSpec) *time.Time { return &v.from }

func DeliveryLiveSpecKeyForTest(v *deliveryLiveSpec) string { return v.key }

func DeliveryLiveSpecKindForTest(v *deliveryLiveSpec) string { return v.kind }

func DeliveryLiveSpecProjectForTest(v *deliveryLiveSpec) string { return v.project }

var DeliveryLiveSpecSeenByForTest = (*deliveryLiveSpec).seenBy

func DeliveryLiveSpecToForTest(v *deliveryLiveSpec) *time.Time { return &v.to }

const DeliveryLiveTimelineForTest = deliveryLiveTimeline

type DeliverySubscriptionForTest = DeliverySubscription

func DeliveryViewComputingForTest(v *deliveryView) bool { return v.computing }

func DeliveryViewDirtyForTest(v *deliveryView) bool { return v.dirty }

var DeliveryViewDueAtForTest = (*deliveryView).dueAt

type DeliveryViewForTest = deliveryView

type DeliveryViewReadForTest = deliveryViewRead

type DeliveryWriteForTest = DeliveryWrite

var DepsCiEvidenceForTest = Deps.CiEvidence

var DerefForTest = Deref

var DetachedFromForTest = DetachedFrom

var DocumentOwnerForTest = DocumentOwner

const DuplicateNudgeScoreForTest = duplicateNudgeScore

const DuplicateRefuseScoreForTest = duplicateRefuseScore

type EditArtifactResponseForTest = EditArtifactResponse

var EncodeDeliveryBodyForTest = encodeDeliveryBody

var EncodeJSONForTest = EncodeJSON

var EncodeListAnswerForTest = EncodeListAnswer

var EncodeLiveEventForTest = EncodeLiveEvent

var ErrReportStaleForTest = ErrReportStale

var ErrRequestKeyTakenOverForTest = ErrRequestKeyTakenOver

type ErrorBodyForTest = ErrorBody

var ErrorfForTest = Errorf

var EventDisplayTreesForTest = eventDisplayTrees

const EventSelectForTest = EventSelect

var EveryReaderForTest = EveryReader

var ExternalURLForTest = externalURL

var FailedAttemptTimesSQLForTest = failedAttemptTimesSQL

func FootnoteParseOfForTest(markdown, artifactID string, ranged bool) footnoteParse {
	parse, err := footnoteParseOf(markdown, artifactID, ranged)
	if err != nil {
		panic(err)
	}
	return parse
}

var NestedBlocksForTest = nestedBlocks

var GitHubSnippetFilesInitForTest = (*GitHubSnippetFiles).init

type GoingActionV2ForTest = GoingActionV2

const GoingCataloguePathForTest = GoingCataloguePath

type GoingEventForTest = GoingEvent

type GoingGrantFieldsForTest struct {
	Expires    *time.Time
	Generation *int64
	Kind       string
	Login      string
}

const GoingGrantSignInForTest = GoingGrantSignIn

var GoingMutationForTest = GoingMutation

func GoingRoutePathForTest(v *GoingRoute) map[string]string { return v.Path }

type GraphExcerptReadForTest = GraphExcerptRead

type GraphReferencesReadForTest = GraphReferencesRead

var HandoffPointerTokenForTest = handoffPointerToken

const HandoffProofFieldForTest = handoffProofField

const HeadlineOptionsForTest = headlineOptions

type HeldRequestKeyFieldsForTest struct {
	Headers  http.Header
	Kept     bool
	Recovery json.RawMessage
	Response []byte
	Status   *int
}

func HubGenerationChangeForTest(v *hubGeneration) *delivery.ChangeCursor { return &v.change }

func HubGenerationFreshForTest(v *hubGeneration) deliveryFreshnessHeard { return v.fresh }

func HubGenerationInboxForTest(v *hubGeneration) *hubInbox { return v.inbox }

func HubGenerationP0ForTest(v *hubGeneration) map[string]struct{} { return v.p0 }

func HubGenerationViewsForTest(v *hubGeneration) map[string]*deliveryView { return v.views }

func HubHeardChangesForTest(v *hubHeard) *bool { return &v.changes }

func HubHeardConnectedForTest(v *hubHeard) bool { return v.connected }

func HubHeardErrorFreeRowForTest(v *hubHeard) bool { return v.errorFreeRow != nil }

func HubHeardEventsForTest(v *hubHeard) *bool { return &v.events }

func HubHeardFreshnessRowForTest(v *hubHeard) bool { return v.freshnessRow }

func HubInboxHeardForTest(v *hubInbox) *hubHeard { return &v.heard }

func HubInboxMuForTest(v *hubInbox) *sync.Mutex { return &v.mu }

type HubTimerForTest = HubTimer

type InboxAskForTest = InboxAsk

type InboxCountRowForTest = InboxCountRow

var InsufficientScopeChallengeForTest = insufficientScopeChallenge

var IntPointersEqualForTest = intPointersEqual

var IntervalOfForTest = IntervalOf

func IssueActorRoleRoleForTest(v *IssueActorRole) string { return v.Role }

type IssueCheckResultsForTest = IssueCheckResults

type IssueCloseBlockerForTest = IssueCloseBlocker

type IssueCloseRecordForTest = IssueCloseRecord

type IssueDesignGateForTest = IssueDesignGate

const IssueHeldQueryForTest = IssueHeldQuery

type IssueListPageV2ForTest = IssueListPageV2

var IssueOwnerForTest = IssueOwner

type IssueRoleHolderSetEntryForTest = IssueRoleHolderSetEntry

type IssueRoleHolderSetForTest = IssueRoleHolderSet

type IssueRoleHolderSetRecordForTest = IssueRoleHolderSetRecord

type JsonArtifactUploadForTest = JsonArtifactUpload

var JsonBodyLimitForTest = jsonBodyLimit

func KeyedAnswerBodyForTest(v *KeyedAnswer) *bytes.Buffer { return &v.Body }

type KeyedAnswerFieldsForTest struct {
	Request *http.Request
	W       http.ResponseWriter
	Unkeyed bool
}

func JudgedRouteJudgeOfForTest(v judgedRoute) CapabilityJudge { return v.Judge }

var JudgedRoutesForTest = JudgedRoutes

const KeyedAnswerKeptForTest = KeyedAnswerKept

var KeyedBodyCloseForTest = (*KeyedBody).Close

var KeyedMethodForTest = KeyedMethod

type KeyedRouteForTest = KeyedRoute

const KindCollectionForTest = KindCollectionForAPI

const KindItemForTest = KindItemForAPI

const KindStateForTest = KindStateForAPI

type KnownSessionForTest = KnownSession

const KnownSessionIDMaxForTest = KnownSessionIDMax

type LegionBoardCardForTest = legionBoardCard

type LegionBoardResponseForTest = LegionBoardResponse

const LegionBoardTelemetryDaysForTest = legionBoardTelemetryDays

type LegionBoardTelemetryForTest = legionBoardTelemetry

const LegionBoardViewForTest = LegionBoardView

var LegionDaemonSessionOfForTest = LegionDaemonSessionOf

const LegionDaemonSessionPrefixForTest = LegionDaemonSessionPrefix

const LegionIssueViewForTest = legionIssueView

var LegionManagedStatusForTest = legionManagedStatus

type LegionOutageRecordForTest = LegionOutageRecord

var LegionProjectOfForTest = LegionProjectOf

var LineWordsDropsForTest = LineWords.drops

var LineWordsForForTest = lineWordsFor

var LineWordsKeepForTest = LineWords.keep

type ListAnswerBytesForTest = ListAnswerBytes

var ListAnswerCacheAnsweredForTest = (*ListAnswerCache).answered

type ListBoundsForTest = ListBoundsForAPI

type LiveKindFieldsForTest struct {
	Resumes bool
	Start   func(ctx context.Context, stream LiveStreamer, sub string, view LiveView, resume *EventsLiveResume) (LiveSubscription, *dispatchwire.LiveError)
}

type LiveKindForTest = LiveKind

func LiveSocketCtxForTest(v *LiveSocket) context.Context { return v.Ctx }

type LiveSocketForTest = LiveSocket

const LiveSocketPatternForTest = LiveSocketPattern

func LiveSocketQueueForTest(v *LiveSocket) chan any { return v.Queue }

var LiveSocketSetAllForTest = (*LiveSocketSet).all

func LiveSocketStreamForTest(v *LiveSocket) *chan LiveStreamFrame { return &v.Stream }

type LiveStreamerForTest = LiveStreamer

type LiveSubscriptionForTest = LiveSubscription

type LiveSubscriptionStreamFieldsForTest struct {
	Socket *LiveSocket
}

var LoadArtifactRowByIDForTest = LoadArtifactRowByID

var LoadCheckResultsForTest = LoadCheckResults

var LockAgentArtifactsForTest = lockAgentArtifacts

func LockDeploymentIssueDependenciesForTest(ctx context.Context, tx pgx.Tx) error {
	_, err := advisorystore.LockDeploymentIssueDependencies(advisorystore.Exclusive).Exec(ctx, tx)
	return err
}

var LockGitHubIssueLinksForTest = lockGitHubIssueLinks

var LockIssueOwnersForTest = LockIssueOwners

// LockIssueTreeForTest holds the tree under root as a write that changes it does.
func LockIssueTreeForTest(ctx context.Context, tx pgx.Tx, root string) error {
	_, err := advisorystore.LockDependencyTree(root, advisorystore.Exclusive).Exec(ctx, tx)
	return err
}

var LockPatchOwnersForTest = LockPatchOwners

var LockPersonMarksForTest = LockPersonMarks

type LoneCRWarnerForTest = LoneCRWarner

type MarkV2ForTest = MarkV2

const MarkdownRoundTripLimitForTest = MarkdownRoundTripLimit

type MarkdownRoundTripResponseForTest = MarkdownRoundTripResponse

const MarksAloneForTest = MarksAlone

const MaxDocumentMarkdownBytesForTest = MaxDocumentMarkdownBytes

const MaxEventReplayForTest = MaxEventReplay

const MaxIntegerColumnForTest = MaxIntegerColumn

const MaxJSONRequestBytesForTest = MaxJSONRequestBytes

const MaxNewArtifactKeyBytesForTest = MaxNewArtifactKeyBytes

const MaxNewArtifactNameBytesForTest = MaxNewArtifactNameBytes

const MeaningEveryProjectForTest = meaningEveryProject

const MeaningOneProjectForTest = meaningOneProject

const MeaningOneProjectJoinedForTest = meaningOneProjectJoined

type MeaningProjectScopeForTest = meaningProjectScope

var MembersDeclaredByForTest = MembersDeclaredBy

const MessageDeliveryColumnsForTest = MessageDeliveryColumns

type MessageRecoveryForTest = MessageRecovery

type MountFieldsForTest struct {
	Name    string
	Policy  *apirefusal.RoutePolicy
	Route   *ApiRoute
	Version ApiVersion
}

func NamedTargetDocumentForTest(v *NamedTarget) string { return v.Document }

var NatsExitWaitArmForTest = (*NatsExitWait).Arm

var NearCopyCheckNotMadeForTest = nearCopyCheckNotMade

const NearCopyNotMadeBoundForTest = NearCopyNotMadeBound

const NearCopyRecordTimeoutForTest = NearCopyRecordTimeout

func NewApiRouteForTest(f ApiRouteFieldsForTest) *ApiRoute {
	return &ApiRoute{Successor: f.Successor, Version: f.Version, Columns: f.Columns, Ref: f.Ref, RouteRow: f.RouteRow}
}

func NewCheckStateHeadForTest(f CheckStateHeadFieldsForTest) *CheckStateHead {
	return &CheckStateHead{Checks: f.Checks, CiMap: f.CiMap, PullRequests: f.PullRequests, Repo: f.Repo, Sha: f.Sha}
}

func NewCheckStatePullRequestForTest(f CheckStatePullRequestFieldsForTest) *checkStatePullRequest {
	return &checkStatePullRequest{IsFormer: f.IsFormer, Number: f.Number, RowRepo: f.RowRepo, WholeRead: f.WholeRead}
}

func NewCheckStateSubjectForTest(f CheckStateSubjectFieldsForTest) *CheckStateSubject {
	return &CheckStateSubject{Head: f.Head, PullRequests: f.PullRequests, Repo: f.Repo}
}

func NewCheckStatesScheduleForTest(f CheckStatesScheduleFieldsForTest) *CheckStatesSchedule {
	return &CheckStatesSchedule{Batch: f.Batch, MinGap: f.MinGap, Part: f.Part, Retry: f.Retry, RetryMax: f.RetryMax, Rounds: f.Rounds}
}

func NewDeliveryLiveSpecForTest(f DeliveryLiveSpecFieldsForTest) *deliveryLiveSpec {
	return &deliveryLiveSpec{at: f.At, from: f.From, issue: f.Issue, kind: f.Kind, preset: f.Preset, project: f.Project, query: f.Query, to: f.To}
}

func NewGoingGrantForTest(f GoingGrantFieldsForTest) *GoingGrant {
	return &GoingGrant{Expires: f.Expires, Generation: f.Generation, Kind: f.Kind, Login: f.Login}
}

func NewHeldRequestKeyForTest(f HeldRequestKeyFieldsForTest) *HeldRequestKey {
	return &HeldRequestKey{Headers: f.Headers, Kept: f.Kept, Recovery: f.Recovery, Response: f.Response, Status: f.Status}
}

func NewKeyedAnswerForTest(f KeyedAnswerFieldsForTest) *KeyedAnswer {
	return &KeyedAnswer{Request: f.Request, W: f.W, Unkeyed: f.Unkeyed}
}

var NewLensForTest = NewLens

func NewLiveKindForTest(f LiveKindFieldsForTest) *LiveKind {
	return &LiveKind{Resumes: f.Resumes, Start: f.Start}
}

func NewLiveSubscriptionStreamForTest(f LiveSubscriptionStreamFieldsForTest) *LiveSubscriptionStream {
	return &LiveSubscriptionStream{Socket: f.Socket}
}

func NewMountForTest(f MountFieldsForTest) *Mount {
	return &Mount{Name: f.Name, Policy: f.Policy, Route: f.Route, Version: f.Version}
}

func NewParentChangeForTest(f ParentChangeFieldsForTest) *parentChange {
	return &parentChange{event: f.Event, parent: f.Parent}
}

func NewParentStatusRuleForTest(f ParentStatusRuleFieldsForTest) *ParentStatusRule {
	return &ParentStatusRule{Projects: f.Projects}
}

func NewPastAnswerForTest(f PastAnswerFieldsForTest) *PastAnswer {
	return &PastAnswer{ResponseWriter: f.ResponseWriter, Absent: f.Absent, Cut: f.Cut, decided: f.Decided, Misnamed: f.Misnamed, Route: f.Route}
}

func NewReasoningCallerForTest(f ReasoningCallerFieldsForTest) *ReasoningCaller {
	return &ReasoningCaller{Proving: f.Proving, Recorded: f.Recorded}
}

func NewReasoningNodeForTest(f ReasoningNodeFieldsForTest) *ReasoningNode {
	return &ReasoningNode{Attributes: f.Attributes, Id: f.Id, Kind: f.Kind, ParentID: f.ParentID, ParentKind: f.ParentKind, Tuples: f.Tuples, Visibility: f.Visibility}
}

func NewReasoningWriteForTest(f ReasoningWriteFieldsForTest) *ReasoningWrite {
	return &ReasoningWrite{At: f.At, Issue: f.Issue, Nodes: f.Nodes, ReasoningCaller: f.ReasoningCaller}
}

func NewReceivingKeyForTest(f ReceivingKeyFieldsForTest) *ReceivingKey {
	return &ReceivingKey{Key: f.Key, Login: f.Login}
}

func NewRefusedRowForTest(f RefusedRowFieldsForTest) *RefusedRow {
	return &RefusedRow{Err: f.Err}
}

func NewRelatedInputForTest(f RelatedInputFieldsForTest) *RelatedInput {
	return &RelatedInput{embedding: f.Embedding, ExcludeIssues: f.ExcludeIssues, KeywordsOnly: f.KeywordsOnly, Project: f.Project, Question: f.Question, record: f.Record, source: f.Source, Text: f.Text, Title: f.Title, Viewer: f.Viewer}
}

func NewRequestKeyClaimForTest(f RequestKeyClaimFieldsForTest) *RequestKeyClaim {
	return &RequestKeyClaim{Attempt: f.Attempt, CreatedAt: f.CreatedAt, Key: f.Key, Login: f.Login}
}

func NewResolvedCallerForTest(f ResolvedCallerFieldsForTest) *ResolvedCaller {
	return &ResolvedCaller{Actor: f.Actor, Err: f.Err, Human: f.Human}
}

func NewRouteRegistriesForTest(f RouteRegistriesFieldsForTest) *RouteRegistries {
	return &RouteRegistries{Api: f.Api, V1Legacy: f.V1Legacy}
}

func NewRouteRegistryForTest(f RouteRegistryFieldsForTest) *routeRegistry {
	return &routeRegistry{Defaults: f.Defaults, Module: f.Module, rows: f.Rows}
}

func NewRuleCallerForTest(f RuleCallerFieldsForTest) *RuleCaller {
	return &RuleCaller{Actor: f.Actor, Broker: f.Broker, Credential: f.Credential, Human: f.Human, Viewer: f.Viewer}
}

func NewRuleStepForTest(f RuleStepFieldsForTest) *RuleStep {
	return &RuleStep{Body: f.Body, Decoded: f.Decoded, Path: f.Path, Route: f.Route, SentPath: f.SentPath}
}

func NewSearchParametersForTest(f SearchParametersFieldsForTest) *SearchParameters {
	return &SearchParameters{Author: f.Author, KeywordsOnly: f.KeywordsOnly, lists: f.Lists, Kinds: f.Kinds, Limit: f.Limit, missingIndexes: f.MissingIndexes, NumberProject: f.NumberProject, Offset: f.Offset, ownKeys: f.OwnKeys, Project: f.Project, Projects: f.Projects, Reading: f.Reading, Since: f.Since, Status: f.Status, Text: f.Text, Trees: f.Trees, Until: f.Until, Versions: f.Versions, Viewer: f.Viewer, Who: f.Who, wideRows: f.WideRows}
}

func NewSpecFormDocumentForTest(f SpecFormDocumentFieldsForTest) *specFormDocument {
	return &specFormDocument{artifact: f.Artifact, Findings: f.Findings, specScope: f.SpecScope, version: f.Version}
}

func NewSpecFormResultForTest(f SpecFormResultFieldsForTest) *specFormResult {
	return &specFormResult{Documents: f.Documents}
}

func NewSpecScopeForTest(f SpecScopeFieldsForTest) *specScope {
	return &specScope{Root: f.Root, Scope: f.Scope}
}

func NewStoredEndForTest(f StoredEndFieldsForTest) *StoredEnd {
	return &StoredEnd{Id: f.Id, Kind: f.Kind}
}

func NewSuggestionSourceForTest(f SuggestionSourceFieldsForTest) *suggestionSource {
	return &suggestionSource{actor: f.Actor, artifactID: f.ArtifactID, askID: f.AskID, issueKey: f.IssueKey, kind: f.Kind}
}

func NewV2IssueListTextKeyForTest(f V2IssueListTextKeyFieldsForTest) *v2IssueListTextKey {
	return &v2IssueListTextKey{examined: f.Examined, filters: f.Filters, routes: f.Routes}
}

func NewV2RequestForTest(f V2RequestFieldsForTest) *V2Request {
	return &V2Request{Body: f.Body, BodyRead: f.BodyRead, Members: f.Members, Raw: f.Raw}
}

func NewWriteConflictCaseForTest(f WriteConflictCaseFieldsForTest) *WriteConflictCase {
	return &WriteConflictCase{Attempt: f.Attempt, Fault: f.Fault, Id: f.Id, Route: f.Route}
}

var NextUTCMidnightForTest = nextUTCMidnight

const NoAdvancesFilterForTest = NoAdvancesFilter

const NoCommitNamedForTest = NoCommitNamed

const NoPlanTaskReasonForTest = noPlanTaskReason

var NodeNotFoundForTest = NodeNotFound

var NullableTextForTest = NullableText

const OnlyV2ForTest = OnlyV2ForAPI

const OptionIncludeChildrenForTest = OptionIncludeChildren

const OptionUnlinkChildrenForTest = OptionUnlinkChildren

func OutsideProjectScopeErrorForTest(covers string) *apicode.Refused {
	return OutsideProjectScopeError(TiedTo(covers))
}

func OwnerEventForTest(own Owner, eventType string, actor model.Actor, payload any) model.Event {
	event := own.Event(actor)
	event.Type, event.Payload = eventType, payload
	return event
}

type OwnerForTest = Owner

var OwnerOfForTest = OwnerOf

var PackageRegistriesForTest = PackageRegistries

type PageForTest[T any] = Page[T]

type PageQueryForTest = PageQuery

type ParentChangeFieldsForTest struct {
	Event  int64
	Parent string
}

const ParentDepthCapForTest = ParentDepthCap

var ParentHistoryArrivalForTest = parentHistory.arrival

type ParentHistoryForTest = parentHistory

var ParentStatusRuleActorForTest = ParentStatusRuleActor

type ParentStatusRuleFieldsForTest struct {
	Projects []string
}

var ParseDeliveryLiveViewForTest = parseDeliveryLiveView

var ParseDeliveryWindowForTest = parseDeliveryWindow

var ParseIssuePriorityForTest = parseIssuePriority

var ParseIssueRepoForTest = ParseIssueRepo

var ParseOptionalRFC3339ForTest = ParseOptionalRFC3339

const PartBodyForTest = PartBodyForAPI

const PartQueryForTest = PartQueryForAPI

type PastAnswerFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Absent         []asof.AbsentField
	Cut            asof.Cut
	Decided        bool
	Misnamed       func(route string, problem string)
	Route          string
}

var PastWaitingOnStatementForTest = pastWaitingOnStatement

var PersonCredentialForTest = personCredential

const PersonMarksLockNamespaceForTest = personMarksLockNamespace

type PersonNodeForTest = PersonNode

const PersonNodeTitleRunesForTest = personNodeTitleRunes

type PersonNodesForTest = PersonNodes

const PointerAppendForTest = PointerAppend

const PointerRetargetForTest = PointerRetarget

var PremortemLensVerdictForTest = Premortem.LensVerdict

func PremortemRiskEarlyWarningForTest(v *PremortemRisk) string { return v.EarlyWarning }

func PremortemRiskHeadingForTest(v *PremortemRisk) string { return v.Heading }

func PremortemRiskPreventionForTest(v *PremortemRisk) string { return v.Prevention }

func PremortemRisksForTest(v *Premortem) []PremortemRisk { return v.Risks }

const PrioritySideDropForTest = prioritySideDrop

const PrioritySideKeepForTest = prioritySideKeep

const PrioritySideOfStatisticsForTest = prioritySideOfStatistics

var ProjectNamedPeopleSQLForTest = projectNamedPeopleSQL

const ProjectPathArtifactForTest = ProjectPathArtifactForAPI

const ProjectPathAskForTest = ProjectPathAskForAPI

const ProjectPathCommentForTest = ProjectPathCommentForAPI

type ProjectPathForTest = ProjectPathForAPI

const ProjectPathIssueForTest = ProjectPathIssueForAPI

const ProjectPathMessageForTest = ProjectPathMessageForAPI

const ProjectPathNoneForTest = ProjectPathNoneForAPI

const ProjectPathProjectForTest = ProjectPathProjectForAPI

const ProjectPathResultForTest = ProjectPathResultForAPI

const ProjectPathSessionForTest = ProjectPathSessionForAPI

const ProjectPrivacyAckPatternForTest = ProjectPrivacyAckPattern

const ProjectPrivacyStatePatternForTest = ProjectPrivacyStatePattern

const PullRequestIssuesSQLForTest = pullRequestIssuesSQL

type QueryerForTest = Queryer

type QueuedLiveEventForTest = QueuedLiveEvent

func QueuedLiveEventWireForTest(v *QueuedLiveEvent) LiveEventFrame { return v.Wire }

var ReadBM25ForTest = readBM25

type ReadEntryForTest = ReadEntry

var ReadIssueActorRoleForTest = ReadIssueActorRole

var ReadSearchEngineForTest = ReadSearchEngine

var ReadSightRowForTest = ReadSightRow

var ReadVerificationApprovalForTest = ReadVerificationApproval

const ReadWritesNothingForTest = ReadWritesNothingForAPI

const ReadWritesStateForTest = ReadWritesStateForAPI

type ReasoningCallerFieldsForTest struct {
	Proving  model.Actor
	Recorded model.Actor
}

type ReasoningNodeFieldsForTest struct {
	Attributes graphstore.Attributes
	Id         string
	Kind       string
	ParentID   string
	ParentKind string
	Tuples     []graphstore.Tuple
	Visibility string
}

type ReasoningNodeForTest = ReasoningNode

type ReasoningWriteFieldsForTest struct {
	At              time.Time
	Issue           string
	Nodes           []ReasoningNode
	ReasoningCaller ReasoningCaller
}

var ReceivingBodiesStartForTest = (*ReceivingBodies).Start

type ReceivingKeyFieldsForTest struct {
	Key   string
	Login string
}

type ReferenceLinkReadForTest = ReferenceLinkRead

const ReferenceTargetsMaxForTest = ReferenceTargetsMax

var RefreshSearchTermStatsForTest = RefreshSearchTermStats

type RefusedRowFieldsForTest struct {
	Err error
}

const RelatedCheckAllowanceForTest = relatedCheckAllowance

const RelatedFoundForTest = RelatedFound

type RelatedInputFieldsForTest struct {
	Embedding     *relatedEmbedding
	ExcludeIssues []string
	KeywordsOnly  bool
	Project       string
	Question      bool
	Record        bool
	Source        suggestionSource
	Text          string
	Title         string
	Viewer        func(context.Context) (model.Viewer, error)
}

type RelatedInputForTest = RelatedInput

var RelatedKeywordExcludingQueryForTest = relatedKeywordExcludingQuery

var RelatedKeywordQueryForTest = relatedKeywordQuery

const RelatedMeaningAllowanceForTest = relatedMeaningAllowance

const RelatedNoneForTest = RelatedNone

const RelatedNotMadeForTest = RelatedNotMade

var RelatedQOpenerForTest = relatedQOpener

type RelatedTermForTest = relatedTerm

const RelatedTermLimitForTest = relatedTermLimit

type RelatedTermsForTest = relatedTerms

const RelayOutcomeBoundForTest = relayOutcomeBound

var ReplayKeptMembersForTest = replayKeptMembers

type RequestBodyForTest = RequestBodyForAPI

func RequestKeyClaimCreatedAtForTest(v *RequestKeyClaim) *time.Time { return &v.CreatedAt }

type RequestKeyClaimFieldsForTest struct {
	Attempt   int
	CreatedAt time.Time
	Key       string
	Login     string
}

type RequestKeyClaimForTest = RequestKeyClaim

type RequestKeyClaimKeyForTest = RequestKeyClaimKey

var RequestWithViewerForTest = RequestWithViewer

const ResolutionAttemptsForTest = ResolutionAttempts

func ResolvedCallerActorForTest(v *ResolvedCaller) *model.Actor { return &v.Actor }

type ResolvedCallerFieldsForTest struct {
	Actor model.Actor
	Err   error
	Human bool
}

type ResolvedCallerForTest = ResolvedCaller

type ResolvedCallerKeyForTest = ResolvedCallerKey

type ReviewerCallForTest = ReviewerCall

func RosterCacheMuForTest(v *RosterCache) *sync.Mutex { return &v.mu }

func RosterCacheSilenceTTLForTest(v *RosterCache) *time.Duration { return &v.SilenceTTL }

func RosterCacheTimeoutForTest(v *RosterCache) *time.Duration { return &v.timeout }

func RosterCacheTtlForTest(v *RosterCache) *time.Duration { return &v.Ttl }

type RouteDeclForTest = RouteDecl

var RouteNameForTest = RouteName

func RouteRegistriesApiForTest(v *RouteRegistries) *routeRegistry { return v.Api }

var RouteRegistriesDeclarationsForTest = RouteRegistries.declarations

type RouteRegistriesFieldsForTest struct {
	Api      *routeRegistry
	V1Legacy *routeRegistry
}

type RouteRegistriesForTest = RouteRegistries

func RouteRegistriesV1LegacyForTest(v *RouteRegistries) *routeRegistry { return v.V1Legacy }

func RouteRegistryDeclsForTest(v *routeRegistry) *[]RouteDecl { return &v.decls }

func RouteRegistryDefaultsForTest(v *routeRegistry) *Policy { return &v.Defaults }

type RouteRegistryFieldsForTest struct {
	Defaults Policy
	Module   string
	Rows     []func(*Server) RouteRow
}

func RouteRegistryModuleForTest(v *routeRegistry) string { return v.Module }

var RouteRegistryRowBuildersForTest = (*routeRegistry).RowBuilders

const RouteRosterQueryForTest = routeRosterQuery

func RouteRouteForTest(v *Route) *ApiRoute { return &v.Route }

type RouteRowForTest = RouteRow

type RouteScopeSetForTest = RouteScopeSet

type RouteShapeForTest = RouteShape

type RuleAtCallForTest = RuleAtCall

func RuleCallerCredentialForTest(v *RuleCaller) *model.Credential { return v.Credential }

type RuleCallerFieldsForTest struct {
	Actor      model.Actor
	Broker     bool
	Credential *model.Credential
	Human      bool
	Viewer     model.Viewer
}

type RuleCallerForTest = RuleCaller

var RuleCallerWithViewerForTest = RuleCaller.WithViewer

type RuleStepFieldsForTest struct {
	Body     []byte
	Decoded  *V2Request
	Path     PathValues
	Route    *ApiRoute
	SentPath string
}

type RuleStepForTest = RuleStep

var ScanCommentDeliveryForTest = ScanCommentDelivery

var ScanMessageDeliveryForTest = ScanMessageDelivery

var ScanSearchRowsForTest = scanSearchRows

const ScopeDeploymentForTest = ScopeDeploymentForAPI

const ScopeProjectForTest = ScopeProjectForAPI

const ScopeSessionForTest = ScopeSessionForAPI

var ScopedCommentSideTablesQueryForTest = scopedCommentSideTablesQuery

var ScopelessCredentialForTest = scopelessCredential

var SearchBM25AnyWordForTest = searchBM25AnyWord

const SearchBM25AuthorForTest = searchBM25Author

var SearchBM25CountArgumentsForTest = searchBM25CountArguments

const SearchBM25IndexForTest = searchBM25Index

var SearchBM25KindIndexForTest = searchBM25KindIndex

const SearchBM25NameIndexForTest = searchBM25NameIndex

const SearchBM25NarrowForTest = searchBM25Narrow

var SearchBM25PathForForTest = searchBM25PathFor

type SearchBM25PathForTest = searchBM25Path

var SearchBM25ReadArgumentsForTest = searchBM25ReadArguments

type SearchBM25ReadForTest = searchBM25Read

var SearchBM25ReadPlanResetForTest = searchBM25ReadPlanReset

var SearchBM25ReadPlanSettingsForTest = searchBM25ReadPlanSettings

var SearchBM25StatementArgumentsForTest = searchBM25StatementArguments

const SearchBM25WideForTest = searchBM25Wide

const SearchDefaultLimitForTest = SearchDefaultLimit

func SearchEngineConditionsForTest(v *searchEngine) string { return v.conditions }

func SearchEngineRankedForTest(v *searchEngine) string { return v.ranked }

var SearchFusedSQLForTest = searchFusedSQL

const SearchFusionKForTest = searchFusionK

var SearchIndexedKindsForTest = SearchIndexedKinds

var SearchKeyFormsForTest = searchKeyForms

var SearchKeywordRankForTest = searchKeywordRank

var SearchKeywordScanForTest = &searchKeywordScan

var SearchKindsCandidateKindsForTest = SearchKinds.candidateKinds

type SearchKindsForTest = SearchKinds

func SearchKindsStatementsForTest(kinds SearchKinds) *searchStatements {
	return kinds.statements(searchKindLists)
}

var SearchKindsStatementsOfForTest = SearchKinds.statements

const SearchMeaningFloorForTest = searchMeaningFloor

var SearchMeaningQueryArgumentsForTest = searchMeaningQueryArguments

var SearchMeaningRankedPageForTest = searchMeaningRankedPage

var SearchMeaningScanForTest = &searchMeaningScan

const SearchMeaningSeenParamForTest = searchMeaningSeenParam

var SearchParametersBm25CountForTest = SearchParameters.bm25Count

func SearchParametersBm25ReadForTest(p SearchParameters, path searchBM25Path) (read string, names bool) {
	parts := searchWordsAlone
	if p.Engine != nil {
		parts = p.Engine.parts()
	}
	return p.bm25Read(path, parts)
}

func SearchParametersBuiltinForTest(v *SearchParameters) *bool { return &v.builtin }

func SearchParametersCountScanForTest(parameters SearchParameters) (set, reset []string) {
	return parameters.countScan("")
}

type SearchParametersFieldsForTest struct {
	Author         string
	KeywordsOnly   bool
	Lists          searchKeywordLists
	Kinds          SearchKinds
	Limit          int
	MissingIndexes store.SearchIndexSet
	NumberProject  string
	Offset         int
	OwnKeys        []string
	Project        string
	Projects       []string
	Reading        *searchReading
	Since          *time.Time
	Status         string
	Text           string
	Trees          bool
	Until          *time.Time
	Versions       *store.TextVersions
	Viewer         model.Viewer
	WideRows       int
	Who            model.Actor
}

type SearchParametersForTest = SearchParameters

func SearchParametersListsForTest(v *SearchParameters) *searchKeywordLists { return &v.lists }

func SearchParametersWideRowsForTest(v *SearchParameters) *int { return &v.wideRows }

func SearchParametersKindsForTest(v *SearchParameters) *SearchKinds { return &v.Kinds }

func SearchParametersLimitForTest(v *SearchParameters) *int { return &v.Limit }

func SearchParametersOffsetForTest(v *SearchParameters) *int { return &v.Offset }

var SearchParametersReadScanForTest = SearchParameters.readScan

func SearchParametersTextForTest(v *SearchParameters) *string { return &v.Text }

var SearchQOpenerForTest = searchQOpener

var SearchQueryArgumentsForTest = searchQueryArguments

var SearchQueryBodyForTest = searchQueryBody

type SearchRecordFiltersForTest = SearchRecordFilters

var SearchScanSettingsForTest = searchScanSettings

const SearchSeenParamForTest = searchSeenParam

const SearchSinceForTest = searchSince

const SearchStatementBoundForTest = SearchStatementBoundForAPI

var SearchStatementEndedForTest = SearchStatementEnded

func SearchStatementsKeywordForTest(v *searchStatements) string { return v.keyword }

func SearchStatementsMeaningEveryForTest(v *searchStatements) string { return v.meaningEvery }

func SearchStatementsMeaningScopedForTest(v *searchStatements) string { return v.meaningScoped }

func SearchStatementsMeaningSeveralForTest(v *searchStatements) string { return v.meaningSeveral }

func SearchStatementsMeaningSeveralJoinedForTest(v *searchStatements) string {
	return v.meaningSeveralJoined
}

type SearchStepForTest = SearchStep

type SearchTermRefreshForTest = searchTermRefresh

const SearchTotalCapForTest = searchTotalCap

const SearchWebsearchTextForTest = searchWebsearchText

var SeenAskStatementForTest = seenAskStatement

type ServerFieldsForTest struct {
	BroadcastResolveBudget time.Duration
	DeploysRefusal         string
	Deps                   Deps
	Lifetime               context.Context
	ServerQuestionsState   ServerQuestionsStateFieldsForTest
	ServerSearchState      ServerSearchStateFieldsForTest
	Telemetry              *telemetry.Reader
}

var ServiceAccountCredentialForTest = serviceAccountCredential

const SideQuestionWaitForTest = SideQuestionWait

const SightFilteredForTest = SightFilteredForAPI

var SightIssueStatementForTest = sightIssueStatement

var SightNotFoundForTest = SightNotFound

const SightOpenOnlyForTest = SightOpenOnlyForAPI

const SightPathForTest = SightPathForAPI

const SightProjectSettingsForTest = SightProjectSettingsForAPI

func SightRowKindForTest(v *sightRow) string { return v.kind }

func SightRowValueOfForTest(v sightRow) string { return v.value }

var SightRowsForTest = SightRows

var SignalForTest = Signal

type SpecFormDocumentFieldsForTest struct {
	Artifact  model.Artifact
	Findings  []SpecFormFinding
	SpecScope specScope
	Version   int
}

type SpecFormDocumentForTest = specFormDocument

type SpecFormErrorForTest = SpecFormError

type SpecFormFindingForTest = SpecFormFinding

const SpecFormFindingsHeldForTest = SpecFormFindingsHeld

var SpecFormRefusalBodyForTest = (*specFormRefusal).body

func SpecFormRefusalFindingsForTest(v *specFormRefusal) []SpecFormFinding { return v.findings }

type SpecFormResultFieldsForTest struct {
	Documents []specFormDocument
}

var SpecFormResultRefusalForTest = specFormResult.refusal

func SpecFormRootsForTest(v *SpecForm) []string { return v.Roots }

var SpecFormSpecFormOfForTest = SpecForm.SpecFormOf

type SpecFormSummaryForTest = SpecFormSummary

type SpecFormTermForTest = specFormTerm

type SpecFormUnreadForTest = specFormUnread

const SpecScopeCoveredForTest = specScopeCovered

type SpecScopeFieldsForTest struct {
	Root  *string
	Scope string
}

func StandInIdForTest(v *StandIn) string { return v.Id }

func StandInNamesForTest(v *StandIn) *NamedTarget { return v.Names }

type StateTargetFieldsForTest struct {
	Address string
	End     StoredEnd
	Kind    string
}

type StatusChangeAnswerForTest = StatusChangeAnswer

type StatusChangeEntryForTest = StatusChangeEntry

type StatusChangeRecoveryForTest = StatusChangeRecovery

type StepPathForTest = StepPath

type StoredEndFieldsForTest struct {
	Id   string
	Kind string
}

func StoredEndIdForTest(v *StoredEnd) string { return v.Id }

func StoredEndKindForTest(v *StoredEnd) string { return v.Kind }

var StoredMarkdownForTest = storedMarkdown

var StringPointersEqualForTest = StringPointersEqual

var SuccessorIsForTest = SuccessorIs

const SuggestionRelatedCountForTest = suggestionRelatedCount

const SuggestionSearchDepthForTest = suggestionSearchDepth

type SuggestionSourceFieldsForTest struct {
	Actor      model.Actor
	ArtifactID string
	AskID      string
	IssueKey   string
	Kind       string
}

const TelemetryConfiguredForTest = telemetryConfigured

var TestHookV2PatternForTest = TestHookV2Pattern

const TokenExpiresHeaderForTest = TokenExpiresHeader

var TransactionNowForTest = TransactionNow

var UnreadDirectRepliesArgsForTest = UnreadDirectRepliesArgs

type UserAgentStateForTest = UserAgentState

var V1LegacyRegistryForTest = v1LegacyRegistry

type V2IssueFilterSetForTest = v2IssueFilterSet

type V2IssueListTextKeyFieldsForTest struct {
	Examined bool
	Filters  v2IssueFilterSet
	Routes   bool
}

func V2QueryForTest[T any](r *http.Request) T { return V2Query[T](r) }

var V2ReaderCutsForTest = v2ReaderCuts

type V2RequestFieldsForTest struct {
	Body     any
	BodyRead bool
	Members  map[string]json.RawMessage
	Raw      []byte
}

type V2RequestForTest = V2Request

var VersionPrefixForTest = VersionPrefix

const ViewQuietForTest = viewQuiet

var ViewerFromForTest = ViewerFrom

var WithHeldViewerForTest = WithHeldViewer

var WithRequestViewerForTest = WithRequestViewer

type WriteAttemptTraceForTest = WriteAttemptTrace

func WriteAttemptTraceRouteForTest(v *WriteAttemptTrace) string { return v.Route }

type WriteConflictCaseFieldsForTest struct {
	Attempt int
	Fault   store.ConflictFault
	Id      string
	Route   string
}

type WriteConflictCaseForTest = WriteConflictCase

func WriteConflictCaseIdForTest(v *WriteConflictCase) string { return v.Id }

func WriteConflictHookCasesForTest(v *WriteConflictHook) *[]WriteConflictCase { return &v.Cases }

func WriteConflictHookMuForTest(v *WriteConflictHook) *sync.Mutex { return &v.Mu }

func WriteConflictHookTracesForTest(v *WriteConflictHook) []*WriteAttemptTrace { return v.Traces }

var WriteErrorForTest = WriteError

var WriteIssueClaimForTest = writeIssueClaim

var WriteReasoningNodesForTest = WriteReasoningNodes

type WriteRecipientFieldsForTest = writeRecipientFields

var ErrSearchOutOfTimeForTest = errSearchOutOfTime

var AdmitCallerForTest = AdmitCaller

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AppendTaskNoticeMessagesForTest = AppendTaskNoticeMessages

type IssueWorkflowSnapshotForTest = IssueWorkflowSnapshot

var LegionRoleTokenOfForTest = LegionRoleTokenOf

type LensKindSourceReadForTest = lensKindSourceRead

func NewSweepCutoffForTest(f SweepCutoffFieldsForTest) *SweepCutoff {
	return &SweepCutoff{At: f.At, Clock: f.Clock}
}

func NewTaskNoticeMessageForTest(f TaskNoticeMessageFieldsForTest) *TaskNoticeMessage {
	return &TaskNoticeMessage{Body: f.Body, Session: f.Session}
}

const OwnedPodSessionsStatementForTest = ownedPodSessionsStatement

const RequestKeyAgentTokenForTest = requestKeyAgentToken

type SweepCutoffFieldsForTest struct {
	At    time.Time
	Clock clock.Clock
}

type TaskNoticeMessageFieldsForTest struct {
	Body    string
	Session string
}

type TaskNoticeMessageForTest = TaskNoticeMessage

// Ref is the reference of the declaration the route was mounted from.
func (r Route) Ref() RouteRef { return r.Route.Ref }

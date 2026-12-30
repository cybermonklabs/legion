//go:build testhooks

package core

import (
	"context"
	"encoding/json"

	"net/http"
	"net/url"
	"sync"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AdmitCallerForTest = AdmitCaller

type AdmittedCallerKeyForTest = admittedCallerKey

const AdviceBoundForTest = adviceBound

type AdviceDeclinedAskForTest = adviceDeclinedAsk

type AmbiguousIDErrorForTest = ambiguousIDError

var AnchorNamesNoBlockForTest = anchorNamesNoBlock

var AnswerEventsQueryForTest = AnswerEventsQuery

const AnyAdvancesFilterForTest = AnyAdvancesFilter

func ApiErrorCodeForTest(v *ApiError) apicode.Code { return v.Code }

type ApiErrorForTest = ApiError

func ApiErrorMessageForTest(v *ApiError) string { return v.Message }

var ApiRegistryForTest = apiRegistry

func ApiRouteColumnsForTest(v *ApiRoute) bool { return v.Columns }

var ApiRouteDecodedForTest = ApiRoute.Decoded

type ApiRouteFieldsForTest struct {
	ApproveApprovalAsks bool
	ApproveStates       []string
	Delegation          DelegationWriteForAPI
	Successor           Successor
	Version             ApiVersion
	Columns             bool
	RouteRow            RouteRow
}

type ApiRouteForTest = ApiRoute

var ApiRoutePolicyForTest = ApiRoute.Policy

func ApiRouteRefForTest(v *ApiRoute) *RouteRef { return &v.Ref }

func ApiRouteRouteRowForTest(v *ApiRoute) RouteRow { return v.RouteRow }

var ApiRouteShapeForTest = ApiRoute.ShapeForAPI

var ApiRouteV2BoundForTest = ApiRoute.v2Bound

const ApiV1ForTest = ApiV1

const ApiV2ForTest = ApiV2

type ApiVersionForTest = ApiVersion

var AppendSearchOriginsForTest = appendSearchOrigins

const ArtifactByIDStatementForTest = ArtifactByIDStatement

type ArtifactReadForTest = ArtifactRead

type ArtifactTextForTest = ArtifactText

type ArtifactUploadResponseForTest = ArtifactUploadResponse

type ArtifactV2ForTest = ArtifactV2

type ArtifactVersionTextForTest = ArtifactVersionText

const AsOfAnswersForTest = AsOfAnswersForAPI

const AsOfNoHistoryForTest = AsOfNoHistoryForAPI

const AsOfParameterForTest = AsOfParameter

var AsServerForTest = AsServer

var AskAnswersStatementForTest = askAnswersStatement

const AskBlockNodeSQLForTest = askBlockNodeSQL

type AskReadForTest = AskRead

var AskRewriteBoundForTest = AskRewriteBound

const AskRewriteStoppedForTest = askRewriteStopped

var AskStateConditionForTest = AskStateCondition

type AskThreadForTest = AskThread

var AskV2ReadArgumentForTest = (*AskV2Read).Argument

var AskV2ReadCountsQueryForTest = AskV2Read.CountsQuery

type AskV2ReadFieldsForTest struct {
	Arguments  []any
	Conditions []string
	Order      string
	ScopeFor   *model.Actor
}

var AskV2ReadOwnerCountQueryForTest = AskV2Read.OwnerCountQuery

var AskV2ReadWhereForTest = (*AskV2Read).Where

var AskV2RowsQueryForTest = AskV2RowsQuery

type AsksWaitingCountForTest = AsksWaitingCount

type AuthorityRuleForTest = AuthorityRuleForAPI

type AuthorityWhereForTest = AuthorityWhereForAPI

const BodyJSONForTest = BodyJSONForAPI

const BodyKindUnionForTest = BodyKindUnionForAPI

const BodyStateUnionForTest = BodyStateUnionForAPI

type BroadcastExclusionForTest = BroadcastExclusion

var BuiltDisplayTreesForTest = BuiltDisplayTrees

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

func CallerKindFactsRefusesForTest(v *callerKindFacts) CallerRefusal { return v.Refuses }

func CallerKindFactsRefusesUnlistedForTest(v *callerKindFacts) bool { return v.RefusesUnlisted }

type CallerKindForTest = callerKind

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

type CheckStatePullRequestFieldsForTest struct {
	IsFormer  bool
	Number    int
	RowRepo   string
	WholeRead string
}

type CheckStatePullRequestForTest = checkStatePullRequest

func CheckStatesHooksAfterComputeForTest(v *CheckStatesHooks) *func(issue string) {
	return &v.AfterCompute
}

type CheckStatesHooksForTest = CheckStatesHooks

func CheckStatesHooksWaitingForTest(v *CheckStatesHooks) *func(at time.Time, ok bool) {
	return &v.Waiting
}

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

var CodePairForTest = CodePair

type CommentInputForTest = CommentInput

var CommentListCacheGetForTest = (*CommentListCache).get

type CommentListKeyFieldsForTest struct {
	Filter string
	Owner  string
	Trees  bool
}

type CommentReadForTest = CommentRead

const CommentRowQueryForTest = CommentRowQuery

func CommentStoreWriteWrittenForTest(v *CommentStoreWrite) graphstore.Uncaused { return v.Written }

var CommentStoredForTest = CommentStored

type ComponentsInputForTest = componentsInput

const CompressedEncodingForTest = CompressedEncoding

const CompressibleMinimumForTest = CompressibleMinimum

const ControllerRuleForTest = ControllerRuleForAPI

var CountBM25ForTest = countBM25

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

func DeliveryFreshnessHeardUnfetchableForTest(v *deliveryFreshnessHeard) int { return v.unfetchable }

func DeliveryHubBackoffForTest(v *DeliveryHub) *func(attempt int) time.Duration { return &v.backoff }

var DeliveryHubCatchUpNowForTest = (*DeliveryHub).catchUpNow

func DeliveryHubClockForTest(v *DeliveryHub) *HubClock { return &v.Clock }

func DeliveryHubDialForTest(v *DeliveryHub) *func(ctx context.Context) (*pgx.Conn, error) {
	return &v.Dial
}

type DeliveryHubForTest = DeliveryHub

func DeliveryHubGenerationForTest(v *DeliveryHub) *hubGeneration { return v.generation }

func DeliveryHubLifetimeForTest(v *DeliveryHub) context.Context { return v.Lifetime }

func DeliveryHubMuForTest(v *DeliveryHub) *sync.Mutex { return &v.mu }

func DeliveryHubNoteCauseForTest(v *deliveryHubNote) string { return v.cause }

func DeliveryHubNoteEventIDForTest(v *deliveryHubNote) int64 { return v.eventID }

type DeliveryHubNoteForTest = deliveryHubNote

func DeliveryHubNoteViewForTest(v *deliveryHubNote) string { return v.view }

func DeliveryHubNoteWhatForTest(v *deliveryHubNote) string { return v.what }

func DeliveryHubObserveForTest(v *DeliveryHub) *func(deliveryHubNote) { return &v.observe }

func DeliveryHubWaitFuncForTest(v *DeliveryHub) func() { return v.Wait }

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
	Reader  *model.Actor
	To      time.Time
	Visible []string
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

var DepsSystemWorkForTest = Deps.SystemWork

var DerefForTest = Deref

var DisplayTreeReaderResolveForTest = (*DisplayTreeReader).Resolve

const DisplayTreesHeaderForTest = DisplayTreesHeader

var DocumentOwnerForTest = DocumentOwner

var DuplicateEqualLexemesQueryForTest = duplicateEqualLexemesQuery

var DuplicateGateTextForTest = duplicateGateText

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

func EventStreamRelayAroundReadForTest(v *EventStreamRelay) *func() (ended func()) {
	return &v.aroundRead
}

func EventStreamRelayDialForTest(v *EventStreamRelay) *func(ctx context.Context) (*pgx.Conn, error) {
	return &v.dial
}

type EventStreamRelayForTest = EventStreamRelay

func EventStreamRelayGenerationForTest(v *EventStreamRelay) *relayGeneration { return v.generation }

func EventStreamRelayMuForTest(v *EventStreamRelay) *sync.Mutex { return &v.mu }

func EventStreamRelayRunningForTest(v *EventStreamRelay) *duty.Work { return &v.running }

var EventStreamRelaySubscribeForTest = (*EventStreamRelay).Subscribe

func EventStreamRelayWaitFuncForTest(v *EventStreamRelay) func() { return v.Wait }

var EveryReaderForTest = EveryReader

var FailedAttemptTimesSQLForTest = failedAttemptTimesSQL

var FootnoteParseOfForTest = footnoteParseOf

type ForeignChildOpenErrorForTest = ForeignChildOpenError

func GitHubSnippetFilesComparedForTest(v *GitHubSnippetFiles) *func() { return &v.compared }

func GitHubSnippetFilesFilesForTest(v *GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.files
}

func GitHubSnippetFilesGenerationsForTest(v *GitHubSnippetFiles) map[string]int64 {
	return v.generations
}

func GitHubSnippetFilesMuForTest(v *GitHubSnippetFiles) *sync.Mutex { return &v.mu }

type GoingActionV2ForTest = GoingActionV2

const GoingActionsPathForTest = goingActionsPath

const GoingCataloguePathForTest = GoingCataloguePath

type GoingEventForTest = GoingEvent

type GoingGrantFieldsForTest struct {
	Expires    *time.Time
	Generation *int64
	Kind       string
	Login      string
}

const GoingGrantSignInForTest = GoingGrantSignIn

type GraphExcerptReadForTest = GraphExcerptRead

type GraphReferencesReadForTest = GraphReferencesRead

var HandoffPointerTokenForTest = handoffPointerToken

const HandoffProofFieldForTest = handoffProofField

const HeadlineOptionsForTest = headlineOptions

type HeldRequestKeyFieldsForTest struct {
	Kept     bool
	Recovery json.RawMessage
	Response []byte
	Status   *int
}

func HubGenerationChangeForTest(v *hubGeneration) *delivery.ChangeCursor { return &v.change }

func HubGenerationConnectedForTest(v *hubGeneration) chan struct{} { return v.connected }

func HubGenerationFreshForTest(v *hubGeneration) deliveryFreshnessHeard { return v.fresh }

func HubGenerationP0ForTest(v *hubGeneration) map[string]struct{} { return v.p0 }

func HubGenerationViewsForTest(v *hubGeneration) map[string]*deliveryView { return v.views }

func HubGenerationWakeChangesForTest(v *hubGeneration) chan struct{} { return v.wakeChanges }

type HubTimerForTest = HubTimer

type InboxAskForTest = InboxAsk

type InboxCountRowForTest = InboxCountRow

var InsufficientScopeChallengeForTest = insufficientScopeChallenge

var IntPointersEqualForTest = intPointersEqual

var IntervalOfForTest = IntervalOf

func IssueActorRoleRoleForTest(v *IssueActorRole) string { return v.Role }

type IssueAskRowForTest = IssueAskRow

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

var ItemBodyBlockForTest = itemBodyBlock

type JsonArtifactUploadForTest = JsonArtifactUpload

var JsonBodyLimitForTest = jsonBodyLimit

const KeptRefusalWithheldForTest = keptRefusalWithheld

var KeyedBodyCloseForTest = (*KeyedBody).Close

var KeyedMethodForTest = KeyedMethod

type KeyedRouteForTest = KeyedRoute

const KindCollectionForTest = KindCollectionForAPI

const KindComputationForTest = KindComputationForAPI

const KindItemForTest = KindItemForAPI

const KindStateForTest = KindStateForAPI

type KnownSessionForTest = KnownSession

const KnownSessionIDMaxForTest = KnownSessionIDMax

type LazyViewerForTest = LazyViewer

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
	Start   func(ctx context.Context, stream LiveStreamer, sub string, view LiveView, resume *EventsLiveResume) (LiveSubscription, *LiveError)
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

var LoadMessageDeliveryAttemptForTest = LoadMessageDeliveryAttempt

const LocalSettingSQLForTest = localSettingSQL

var LockAgentArtifactsForTest = lockAgentArtifacts

var LockDeploymentIssueDependenciesForTest = LockDeploymentIssueDependencies

var LockGitHubIssueLinksForTest = lockGitHubIssueLinks

var LockIssueOwnersForTest = LockIssueOwners

var LockPatchOwnersForTest = LockPatchOwners

var LockPersonMarksForTest = LockPersonMarks

var LockProjectIssueDependenciesForTest = lockProjectIssueDependencies

type LoneCRWarnerForTest = LoneCRWarner

var LostReaderObserverForTest = &lostReaderObserver

type MarkV2ForTest = MarkV2

const MarkdownRoundTripLimitForTest = MarkdownRoundTripLimit

type MarkdownRoundTripResponseForTest = MarkdownRoundTripResponse

const MarksAloneForTest = MarksAlone

const MaxAskInputUnitsForTest = MaxAskInputUnits

const MaxDocumentMarkdownBytesForTest = MaxDocumentMarkdownBytes

const MaxEventReplayForTest = MaxEventReplay

const MaxIntegerColumnForTest = MaxIntegerColumn

const MaxJSONRequestBytesForTest = MaxJSONRequestBytes

const MaxNewArtifactKeyBytesForTest = MaxNewArtifactKeyBytes

const MeaningEveryProjectForTest = meaningEveryProject

const MeaningOneProjectForTest = meaningOneProject

const MeaningOneProjectJoinedForTest = meaningOneProjectJoined

type MeaningProjectScopeForTest = meaningProjectScope

var MembersDeclaredByForTest = MembersDeclaredBy

const MessageDeliveryColumnsForTest = MessageDeliveryColumns

type MessageRecoveryForTest = MessageRecovery

type MountFieldsForTest struct {
	Route *ApiRoute
}

type MountForTest = Mount

type MountKeyForTest = MountKey

type MovedApprovalRequestForTest = movedApprovalRequest

type MyReviewsReadForTest = MyReviewsRead

var NatsExitWaitArmForTest = (*NatsExitWait).Arm

var NearCopyCheckUnrecordedForTest = nearCopyCheckUnrecorded

const NearCopyNotMadeBoundForTest = NearCopyNotMadeBound

var NearCopyScoreTermsForTest = nearCopyScoreTerms

func NewApiRouteForTest(f ApiRouteFieldsForTest) *ApiRoute {
	return &ApiRoute{ApproveApprovalAsks: f.ApproveApprovalAsks, ApproveStates: f.ApproveStates, Delegation: f.Delegation, Successor: f.Successor, Version: f.Version, Columns: f.Columns, RouteRow: f.RouteRow}
}

func NewAskV2ReadForTest(f AskV2ReadFieldsForTest) *AskV2Read {
	return &AskV2Read{Arguments: f.Arguments, conditions: f.Conditions, Order: f.Order, ScopeFor: f.ScopeFor}
}

func NewCheckStatePullRequestForTest(f CheckStatePullRequestFieldsForTest) *checkStatePullRequest {
	return &checkStatePullRequest{IsFormer: f.IsFormer, Number: f.Number, RowRepo: f.RowRepo, WholeRead: f.WholeRead}
}

func NewCheckStatesScheduleForTest(f CheckStatesScheduleFieldsForTest) *CheckStatesSchedule {
	return &CheckStatesSchedule{Batch: f.Batch, MinGap: f.MinGap, Part: f.Part, Retry: f.Retry, RetryMax: f.RetryMax, Rounds: f.Rounds}
}

func NewCommentListKeyForTest(f CommentListKeyFieldsForTest) *CommentListKey {
	return &CommentListKey{filter: f.Filter, owner: f.Owner, trees: f.Trees}
}

func NewDeliveryLiveSpecForTest(f DeliveryLiveSpecFieldsForTest) *deliveryLiveSpec {
	return &deliveryLiveSpec{at: f.At, from: f.From, issue: f.Issue, kind: f.Kind, preset: f.Preset, project: f.Project, query: f.Query, reader: f.Reader, to: f.To, visible: f.Visible}
}

func NewGoingGrantForTest(f GoingGrantFieldsForTest) *GoingGrant {
	return &GoingGrant{Expires: f.Expires, Generation: f.Generation, Kind: f.Kind, Login: f.Login}
}

func NewHeldRequestKeyForTest(f HeldRequestKeyFieldsForTest) *HeldRequestKey {
	return &HeldRequestKey{Kept: f.Kept, Recovery: f.Recovery, Response: f.Response, Status: f.Status}
}

func NewLiveKindForTest(f LiveKindFieldsForTest) *LiveKind {
	return &LiveKind{Resumes: f.Resumes, Start: f.Start}
}

func NewLiveSubscriptionStreamForTest(f LiveSubscriptionStreamFieldsForTest) *LiveSubscriptionStream {
	return &LiveSubscriptionStream{Socket: f.Socket}
}

func NewMountForTest(f MountFieldsForTest) *Mount {
	return &Mount{Route: f.Route}
}

func NewPageForTest[T any](items []T, total int, query PageQuery) Page[T] {
	return NewPage[T](items, total, query)
}

func NewParentChangeForTest(f ParentChangeFieldsForTest) *parentChange {
	return &parentChange{event: f.Event, parent: f.Parent}
}

func NewParentStatusRuleForTest(f ParentStatusRuleFieldsForTest) *ParentStatusRule {
	return &ParentStatusRule{Projects: f.Projects}
}

func NewPastAnswerForTest(f PastAnswerFieldsForTest) *PastAnswer {
	return &PastAnswer{ResponseWriter: f.ResponseWriter, Absent: f.Absent, Cut: f.Cut, Misnamed: f.Misnamed, Route: f.Route}
}

func NewReadAttemptForTest(f ReadAttemptFieldsForTest) *ReadAttempt {
	return &ReadAttempt{began: f.Began}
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

func NewRelatedInputForTest(f RelatedInputFieldsForTest) *RelatedInput {
	return &RelatedInput{ExcludeIssues: f.ExcludeIssues, KeywordsOnly: f.KeywordsOnly, Project: f.Project, Question: f.Question, record: f.Record, source: f.Source, Text: f.Text, Title: f.Title, Viewer: f.Viewer}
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

func NewSearchParametersForTest(f SearchParametersFieldsForTest) *SearchParameters {
	return &SearchParameters{Author: f.Author, Clock: f.Clock, Deadline: f.Deadline, Display: f.Display, KeywordsOnly: f.KeywordsOnly, Kinds: f.Kinds, Limit: f.Limit, missingIndexes: f.MissingIndexes, NumberProject: f.NumberProject, Offset: f.Offset, ownKeys: f.OwnKeys, Project: f.Project, Projects: f.Projects, Reading: f.Reading, Since: f.Since, Status: f.Status, Text: f.Text, Trees: f.Trees, Until: f.Until, Versions: f.Versions, Viewer: f.Viewer, WaitForMeaning: f.WaitForMeaning, Who: f.Who}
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
	return &V2Request{Body: f.Body, BodyRead: f.BodyRead, Members: f.Members}
}

var NextUTCMidnightForTest = nextUTCMidnight

const NoAdvancesFilterForTest = NoAdvancesFilter

const NoCommitNamedForTest = NoCommitNamed

const NoPlanTaskReasonForTest = noPlanTaskReason

var NodeNotFoundForTest = NodeNotFound

var NullableTextForTest = NullableText

var ObserveSnapshotOnceBeganForTest = &observeSnapshotOnceBegan

const OnlyV2ForTest = OnlyV2ForAPI

type OpenAskOwnerForTest = OpenAskOwner

const OptionIncludeChildrenForTest = OptionIncludeChildren

const OptionUnlinkChildrenForTest = OptionUnlinkChildren

var OutsideProjectScopeErrorForTest = OutsideProjectScopeError

var OwnerEventForTest = Owner.Event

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

var ParseMyAnswersPageForTest = ParseMyAnswersPage

var ParseOptionalRFC3339ForTest = ParseOptionalRFC3339

const PartBodyForTest = PartBodyForAPI

const PartQueryForTest = PartQueryForAPI

type PastAnswerFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Absent         []asof.AbsentField
	Cut            asof.Cut
	Misnamed       func(route string, problem string)
	Route          string
}

var PastWaitingOnStatementForTest = pastWaitingOnStatement

var PersonCredentialForTest = personCredential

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

const PriceUnheldTermsForTest = priceUnheldTerms

const PrioritySideDropForTest = prioritySideDrop

type PrioritySideForTest = PrioritySide

const PrioritySideKeepForTest = prioritySideKeep

const PrioritySideOfStatisticsForTest = prioritySideOfStatistics

var ProjectKeptIssueKeysForTest = projectKeptIssueKeys

const ProjectPathArtifactForTest = ProjectPathArtifactForAPI

const ProjectPathAskForTest = ProjectPathAskForAPI

const ProjectPathCommentForTest = ProjectPathCommentForAPI

type ProjectPathForTest = ProjectPathForAPI

const ProjectPathIssueForTest = ProjectPathIssueForAPI

const ProjectPathMessageForTest = ProjectPathMessageForAPI

const ProjectPathNoneForTest = ProjectPathNoneForAPI

const ProjectPathProjectForTest = ProjectPathProjectForAPI

const ProjectPathResultForTest = ProjectPathResultForAPI

const ProjectPrivacyAckPatternForTest = ProjectPrivacyAckPattern

const ProjectPrivacyStatePatternForTest = ProjectPrivacyStatePattern

type QueryerForTest = Queryer

type QuestionMapReadHooksForTest = QuestionMapReadHooks

type QueuedLiveEventForTest = QueuedLiveEvent

func QueuedLiveEventWireForTest(v *QueuedLiveEvent) LiveEventFrame { return v.Wire }

type ReadAttemptFieldsForTest struct {
	Began bool
}

type ReadAttemptKeyForTest = ReadAttemptKey

var ReadBM25ForTest = readBM25

type ReadEntryForTest = ReadEntry

var ReadIssueActorRoleForTest = ReadIssueActorRole

var ReadSearchEngineForTest = ReadSearchEngine

var ReadVerificationApprovalForTest = ReadVerificationApproval

const ReadWritesNothingForTest = ReadWritesNothingForAPI

const ReadWritesStateForTest = ReadWritesStateForAPI

var ReaderArtifactAsksQueryAllForTest = readerArtifactAsksQueryAll

var ReaderIssueAsksQueryAllForTest = readerIssueAsksQueryAll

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

type ReferenceLinkReadForTest = ReferenceLinkRead

type ReferenceQuestionsForTest = ReferenceQuestions

const ReferenceTargetsMaxForTest = ReferenceTargetsMax

var RefreshSearchTermStatsForTest = RefreshSearchTermStats

const RelatedCheckAllowanceForTest = relatedCheckAllowance

type RelatedExclusionForTest = relatedExclusion

const RelatedFoundForTest = RelatedFound

type RelatedInputFieldsForTest struct {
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

var RelatedKeywordMatchesQueryForTest = relatedKeywordMatchesQuery

var RelatedKeywordQueryForTest = relatedKeywordQuery

var RelatedMatchArgumentsForTest = relatedMatchArguments

var RelatedMatchKeywordsForTest = relatedMatchKeywords

var RelatedMatchesArgumentsForTest = relatedMatches.arguments

type RelatedMatchesForTest = relatedMatches

const RelatedMeaningAllowanceForTest = relatedMeaningAllowance

const RelatedMeaningAndKeywordsForTest = RelatedMeaningAndKeywords

var RelatedMeaningScopedStatementForTest = relatedMeaningScopedStatement

const RelatedNoneForTest = RelatedNone

const RelatedNotMadeForTest = RelatedNotMade

var RelatedOtherProjectsSQLForTest = relatedOtherProjectsSQL

func RelatedStatementPlainForTest(v *relatedStatement) string { return v.plain }

type RelatedTermForTest = relatedTerm

const RelatedTermLimitForTest = relatedTermLimit

var RelatedTermSetSQLForTest = relatedTermSetSQL

type RelatedTermsForTest = relatedTerms

func RelayGenerationCursorForTest(v *relayGeneration) int64 { return v.cursor }

func RelayGenerationStreamForTest(v *relayGeneration) *events.Stream[RelayedEvent] { return v.stream }

const RelayOutcomeBoundForTest = relayOutcomeBound

func RelaySubscriptionCancelForTest(v *RelaySubscription) func() { return v.Cancel }

func RelaySubscriptionEventsForTest(v *RelaySubscription) <-chan RelayedEvent { return v.Events }

func RelaySubscriptionHeadForTest(v *RelaySubscription) int64 { return v.Head }

type RelayedEventForTest = RelayedEvent

var RenderCodeForTest = renderCode

var ReplayKeptMembersForTest = replayKeptMembers

var ReplyBlockOwnerForTest = ReplyBlockOwner

const ReplyChainQueryForTest = ReplyChainQuery

type RequestBodyForTest = RequestBodyForAPI

const RequestKeyAgentTokenForTest = requestKeyAgentToken

func RequestKeyClaimCreatedAtForTest(v *RequestKeyClaim) *time.Time { return &v.CreatedAt }

type RequestKeyClaimFieldsForTest struct {
	Attempt   int
	CreatedAt time.Time
	Key       string
	Login     string
}

type RequestKeyClaimForTest = RequestKeyClaim

type RequestKeyClaimKeyForTest = RequestKeyClaimKey

type RequestViewerKeyForTest = RequestViewerKey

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

type RouteAnswerForTest = RouteAnswer

var RouteDeclBodyLimitForTest = RouteDecl.BodyLimitForAPI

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

const RunHeartbeatLapseForTest = RunHeartbeatLapse

var ScanCommentDeliveryForTest = ScanCommentDelivery

var ScanMessageDeliveryForTest = ScanMessageDelivery

var ScanSearchRowsForTest = scanSearchRows

const ScopeDeploymentForTest = ScopeDeploymentForAPI

const ScopeProjectForTest = ScopeProjectForAPI

const ScopeSessionForTest = ScopeSessionForAPI

var ScopedCommentSideTablesQueryForTest = scopedCommentSideTablesQuery

var ScopelessCredentialForTest = scopelessCredential

var SearchBM25AnyWordForTest = searchBM25AnyWord

const SearchBM25CountIndexForTest = searchBM25CountIndex

const SearchBM25NarrowForTest = searchBM25Narrow

var SearchBM25ReadArgumentsForTest = searchBM25ReadArguments

type SearchBM25ReadForTest = searchBM25Read

var SearchBM25StatementArgumentsForTest = searchBM25StatementArguments

const SearchDefaultLimitForTest = SearchDefaultLimit

func SearchEngineConditionsForTest(v *searchEngine) string { return v.conditions }

func SearchEngineRankedForTest(v *searchEngine) string { return v.ranked }

var SearchFusedSQLForTest = searchFusedSQL

const SearchFusionKForTest = searchFusionK

var SearchIndexedKindsForTest = SearchIndexedKinds

var SearchKeywordRankForTest = searchKeywordRank

var SearchKeywordScanForTest = &searchKeywordScan

var SearchKindsCandidateKindsForTest = SearchKinds.candidateKinds

type SearchKindsForTest = SearchKinds

var SearchKindsStatementsForTest = SearchKinds.statements

const SearchMeaningFloorForTest = searchMeaningFloor

var SearchMeaningQueryArgumentsForTest = searchMeaningQueryArguments

var SearchMeaningRankedPageForTest = searchMeaningRankedPage

var SearchMeaningScanForTest = &searchMeaningScan

const SearchMeaningSeenParamForTest = searchMeaningSeenParam

const SearchOneProjectForTest = searchOneProject

var SearchParametersBm25ReadForTest = SearchParameters.bm25Read

func SearchParametersBuiltinForTest(v *SearchParameters) *bool { return &v.builtin }

type SearchParametersFieldsForTest struct {
	Author         string
	Clock          clock.Clock
	Deadline       time.Time
	Display        bool
	KeywordsOnly   bool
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
	WaitForMeaning bool
	Who            model.Actor
}

type SearchParametersForTest = SearchParameters

func SearchParametersKindsForTest(v *SearchParameters) *SearchKinds { return &v.Kinds }

func SearchParametersLimitForTest(v *SearchParameters) *int { return &v.Limit }

func SearchParametersOffsetForTest(v *SearchParameters) *int { return &v.Offset }

func SearchParametersProjectForTest(v *SearchParameters) *string { return &v.Project }

var SearchParametersReadScanForTest = SearchParameters.readScan

var SearchParametersStatementsForTest = SearchParameters.statements

func SearchParametersTextForTest(v *SearchParameters) *string { return &v.Text }

var SearchProjectScopeOfOwnedReadableForTest = searchProjectScope.ofOwnedReadable

var SearchProjectScopeOfReadableForTest = searchProjectScope.ofReadable

var SearchQOpenerForTest = searchQOpener

var SearchQueryArgumentsForTest = searchQueryArguments

var SearchQueryBodyForTest = searchQueryBody

type SearchRecordFiltersForTest = SearchRecordFilters

var SearchRowFiltersForTest = searchRowFilters

var SearchScanSettingsForTest = searchScanSettings

const SearchSeenParamForTest = searchSeenParam

const SearchSinceForTest = searchSince

const SearchStatementBoundForTest = SearchStatementBoundForAPI

var SearchStatementEndedForTest = SearchStatementEnded

func SearchStatementsKeywordForTest(v *searchStatements) string { return v.keyword }

func SearchStatementsMeaningEveryForTest(v *searchStatements) string { return v.meaningEvery }

func SearchStatementsMeaningScopedForTest(v *searchStatements) string { return v.meaningScoped }

var SearchStatusCommentVectorSQLForTest = searchStatusCommentVectorSQL

type SearchStepForTest = SearchStep

type SearchTermRefreshForTest = searchTermRefresh

const SearchTotalCapForTest = searchTotalCap

const SearchViewerForTest = searchViewer

const SearchWebsearchTextForTest = searchWebsearchText

var SeenAskStatementForTest = seenAskStatement

type ServerFieldsForTest struct {
	BroadcastResolveBudget time.Duration
	DeploysRefusal         string
	Deps                   Deps
	Lifetime               context.Context
	ServerSearchState      ServerSearchStateFieldsForTest
	Telemetry              *telemetry.Reader
}

var ServiceAccountCredentialForTest = serviceAccountCredential

const ServiceLoginPrefixForTest = ServiceLoginPrefix

type ShapedCommentForTest = ShapedComment

var ShapedCommentsForTest = ShapedComments

const SideQuestionWaitForTest = SideQuestionWait

const SightFilteredForTest = SightFilteredForAPI

var SightIssueStatementForTest = sightIssueStatement

var SightNotFoundForTest = SightNotFound

const SightOpenOnlyForTest = SightOpenOnlyForAPI

const SightPathForTest = SightPathForAPI

const SightProjectSettingsForTest = SightProjectSettingsForAPI

func SightRowKindForTest(v *sightRow) string { return v.kind }

func SightRowValueOfForTest(v sightRow) string { return v.value }

var SightStatementsForTest = SightStatements

var SignalForTest = Signal

var SnapshotViewerOfForTest = SnapshotViewerOf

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

var SpecFormSpecFormOfForTest = SpecForm.SpecFormOf

type SpecFormSummaryForTest = SpecFormSummary

type SpecFormTermForTest = specFormTerm

type SpecFormUnreadForTest = specFormUnread

const SpecScopeCoveredForTest = specScopeCovered

type SpecScopeFieldsForTest struct {
	Root  *string
	Scope string
}

type StateTargetFieldsForTest struct {
	Address string
	End     StoredEnd
	Kind    string
}

type StatusChangeAnswerForTest = StatusChangeAnswer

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

type SupersededApprovalForTest = supersededApproval

const TelemetryConfiguredForTest = telemetryConfigured

var TestHookV2PatternForTest = TestHookV2Pattern

var ThreadPageArgsForTest = ThreadPage.Args

var TimestampValueForTest = TimestampValue

const TokenExpiresHeaderForTest = TokenExpiresHeader

var TransactionNowForTest = TransactionNow

var UnreadDirectRepliesArgsForTest = UnreadDirectRepliesArgs

type UserAgentStateForTest = UserAgentState

type UserAskSnoozeForTest = UserAskSnooze

var V1LegacyRegistryForTest = v1LegacyRegistry

type V2IssueFilterSetForTest = v2IssueFilterSet

var V2IssueListBuiltByKeyForTest = V2IssueListBuiltByKey

type V2IssueListTextKeyFieldsForTest struct {
	Examined bool
	Filters  v2IssueFilterSet
	Routes   bool
}

var V2IssueListTextKeyNameForTest = v2IssueListTextKey.Name

func V2IssueListTextKeyRoutesForTest(v *v2IssueListTextKey) bool { return v.routes }

func V2QueryForTest[T any](r *http.Request) T { return V2Query[T](r) }

var V2ReaderCutsForTest = v2ReaderCuts

type V2RequestFieldsForTest struct {
	Body     any
	BodyRead bool
	Members  map[string]json.RawMessage
}

type V2RequestForTest = V2Request

var VersionPrefixForTest = VersionPrefix

const ViewQuietForTest = viewQuiet

var ViewerFromForTest = ViewerFrom

var ViewerHidesRowsForTest = ViewerHidesRows

var ViewerReadsForTest = ViewerReads

var WantsDisplayTreesForTest = WantsDisplayTrees

var WithHeldViewerForTest = WithHeldViewer

var WithRequestViewerForTest = WithRequestViewer

type WithheldRefusalForTest = withheldRefusal

var WriteReasoningNodesForTest = WriteReasoningNodes

type WriteRecipientFieldsForTest = writeRecipientFields

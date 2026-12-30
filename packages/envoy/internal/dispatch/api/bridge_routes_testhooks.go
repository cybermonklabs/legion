//go:build testhooks

package api

import (
	"bytes"
	"context"
	"io"
	"net/http"

	pgx "github.com/jackc/pgx/v5"
	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerLessNamesForTest = answerLessNames

var AnswerNotModifiedForTest = answerNotModified

var ApiRouteRichRefusalsForTest = apiRoute.richRefusals

var ApiRouteTagsItsAnswersForTest = apiRoute.tagsItsAnswers

func ArtifactUploadInputContentForTest(v *artifactUploadInput) []byte { return v.content }

func ArtifactUploadPreparationErrForTest(v *artifactUploadPreparation) error { return v.err }

type ArtifactUploadPreparationForTest = artifactUploadPreparation

func ArtifactUploadPreparationInputForTest(v *artifactUploadPreparation) *artifactUploadInput {
	return &v.input
}

const AsOfCallerForTest = asOfCaller

const AsOfCallerRowForTest = asOfCallerRow

const AsOfCallerV2RowForTest = asOfCallerV2Row

const AsOfMemberReadsForTest = asOfMemberReads

const AsOfMemberReadsRowForTest = asOfMemberReadsRow

const AsOfMemberReadsV2RowForTest = asOfMemberReadsV2Row

const AsOfUnsetForTest = asOfUnset

var AttachEventTreesForTest = attachEventTrees

func BindRequestKeyRecoveryForTest[T recoveryPoint](ctx context.Context, tx pgx.Tx, point T) error {
	return bindRequestKeyRecovery[T](ctx, tx, point)
}

const BodyNoneForTest = bodyNone

type BoundaryMaskFieldsForTest struct {
	Boundary []byte
	W        io.Writer
}

var BoundaryMaskFlushForTest = (*boundaryMask).flush

var BrokerAccountRefusalsForTest = brokerAccountRefusals

type BrokerCallForTest = brokerCall

var BrokerDecisionCallForTest = brokerDecisionCall

var BrokerDismissalCallForTest = brokerDismissalCall

var BrokerGrantsCallForTest = brokerGrantsCall

var BrokerLookupCallForTest = brokerLookupCall

var BrokerMachineLoginsCallForTest = brokerMachineLoginsCall

const BrokerNotFoundCodeForTest = brokerNotFoundCode

var BrokerPendingCallForTest = brokerPendingCall

type BrokerRefusalV2ForTest = brokerRefusalV2

var BrokerRevokeGrantCallForTest = brokerRevokeGrantCall

var BrokerRevokeMachineLoginCallForTest = brokerRevokeMachineLoginCall

var BrokerRevokeSignInCallForTest = brokerRevokeSignInCall

var BrokerSignInsCallForTest = brokerSignInsCall

var BuildGoingCatalogueWithForTest = buildGoingCatalogueWith

const CallerAuthorForTest = callerAuthor

const CallerIssueCloserForTest = callerIssueCloser

const CallerIssueCreatorForTest = callerIssueCreator

func CallerKindFactsAuthForTest(v *callerKindFacts) string { return v.auth }

type CallerKindFactsFieldsForTest struct {
	Auth                string
	Code                apicode.Code
	LateGate            func(s *server, route apiRoute, next http.HandlerFunc) http.HandlerFunc
	LateRefuses         callerRefusal
	LateRefusesUnlisted bool
	Message             string
	Name                string
	OwnSession          bool
	Refuses             callerRefusal
	RefusesUnlisted     bool
	Services            serviceList
}

type CallerKindFactsForTest = callerKindFacts

var CallerKindFactsLacksForTest = callerKindFacts.lacks

func CallerKindFactsLateGateForTest(v *callerKindFacts) func(s *server, route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return v.lateGate
}

func CallerKindFactsLateRefusesForTest(v *callerKindFacts) callerRefusal { return v.lateRefuses }

func CallerKindFactsLateRefusesUnlistedForTest(v *callerKindFacts) bool { return v.lateRefusesUnlisted }

func CallerKindFactsNameForTest(v *callerKindFacts) string { return v.name }

func CallerKindFactsOwnSessionForTest(v *callerKindFacts) bool { return v.ownSession }

func CallerKindFactsOwnSessionOfForTest(v callerKindFacts) bool { return v.ownSession }

func CallerKindFactsPathForTest(v *callerKindFacts) string { return v.path }

func CallerKindFactsScopeRefusesForTest(v *callerKindFacts) callerRefusal { return v.scopeRefuses }

func CallerKindFactsSocketGateForTest(v *callerKindFacts) func(s *server, next http.HandlerFunc) http.HandlerFunc {
	return v.socketGate
}

var CallerKindNameForTest = callerKindName

const CallerPageOrBrokerTokenForTest = callerPageOrBrokerToken

const CallerProjectControllerForTest = callerProjectController

var CallerRuleAlternativeForTest = callerRuleAlternative

var CallerRuleRefusalsForTest = callerRuleRefusals

const CallerSettingsForTest = callerSettings

const CallerSignInApproveForTest = callerSignInApprove

const CallerSignInPersonForTest = callerSignInPerson

const CallerSubscriptionRemoverForTest = callerSubscriptionRemover

const CallerTaskExecutionDaemonForTest = callerTaskExecutionDaemon

const CallerTaskReleaseForTest = callerTaskRelease

const CallerThePersonForTest = callerThePerson

const CallerUndeclaredForTest = callerUndeclared

const CanonicalWriteValueHeaderForTest = canonicalWriteValueHeader

type CiSupersedingRunFieldsForTest struct {
	Id      int64
	Outcome ciSupersession
}

func CloseCheckReadRefusalForTest(v *closeCheckRead) error { return v.refusal }

type CommentThreadOptionsFieldsForTest struct {
	IncludeBlocks bool
	V2            bool
}

var ComposedRoutesForTest = composedRoutes

var DeclaredSocketForTest = declaredSocket

var DeclaresMemberForTest = declaresMember

var DeliverWriteAnswerForTest = deliverWriteAnswer

func DisplayTreeReaderTextsForTest(v *displayTreeReader) []readDisplayText { return v.texts }

const DocumentOwnerNoneForTest = documentOwnerNone

type DocumentSocketForTest = documentSocket

const DocumentSocketPatternForTest = documentSocketPattern

const DownloadCacheControlForTest = downloadCacheControl

var ErrNoRequestViewerForTest = errNoRequestViewer

var ErrViewerCallerMismatchForTest = errViewerCallerMismatch

var EventDisplayTextsForTest = eventDisplayTexts

const EventFromForTest = eventFrom

type EventListOptionsFieldsForTest struct {
	Descending bool
	Limit      int
}

var EventLogRecordVisibilityForTest = eventLogRecordVisibility

const GitHubRequestsMetricForTest = gitHubRequestsMetric

var GzipListAnswerForTest = gzipListAnswer

func HeldRequestKeyStatusForTest(v *heldRequestKey) **int { return &v.status }

var HeldRequestKeyStoredSuccessForTest = heldRequestKey.storedSuccess

const HorizonLagSecondsForTest = horizonLagSeconds

const HorizonObserveEveryForTest = horizonObserveEvery

type IdRouteForTest = idRoute

var IfNoneMatchMatchesForTest = ifNoneMatchMatches

const IncludedPageMaxForTest = includedPageMax

const IssueContinuationWriteNoteForTest = issueContinuationWriteNote

func KeptNameIdForTest(v *keptName) string { return v.id }

func KeptNameKindForTest(v *keptName) string { return v.kind }

var KeptNamesReadableQueryForTest = keptNamesReadableQuery

func KeptPlaceNamesForTest(v *keptPlace) []keptName { return v.names }

var KeptPlacesOfForTest = keptPlacesOf

func KeyedAnswerBodyForTest(v *keyedAnswer) *bytes.Buffer { return &v.body }

var KeyedAnswerDeliverForTest = (*keyedAnswer).deliver

type KeyedAnswerFieldsForTest struct {
	Request *http.Request
	W       http.ResponseWriter
}

var KeyedAnswerFinalStatusForTest = (*keyedAnswer).finalStatus

const KeyedAnswerKeptForTest = keyedAnswerKept

func KeyedAnswerPassedForTest(v *keyedAnswer) bool { return v.passed }

func KeyedAnswerRecipientsForTest(v *keyedAnswer) *model.WriteRecipients { return v.recipients }

const KeyedBookkeepingForTest = keyedBookkeeping

const KeyedLeaseRenewalForTest = keyedLeaseRenewal

const KindLogForTest = kindLog

type LazyViewerFieldsForTest struct {
	Caller model.Actor
	Held   bool
	Viewer model.Viewer
}

func LazyViewerViewerForTest(v *lazyViewer) model.Viewer { return v.viewer }

var LeaveOutForTest = leaveOut

var LinkSuccessorForTest = linkSuccessor

var LoadCheckResultsForTest = loadCheckResults

const MaintenanceSweepBatchForTest = maintenanceSweepBatch

var MarkCISupersessionForTest = markCISupersession

var MarkPathIDHiddenForTest = markPathIDHidden

type MarkStaleV2ForTest = markStaleV2

var MaskedBoundaryForTest = maskedBoundary

var MisnamedAbsentPanicsForTest = &misnamedAbsentPanics

const NearCopyCheckFailedForTest = nearCopyCheckFailed

const NearCopyCheckUnrecordedUnreadableForTest = nearCopyCheckUnrecordedUnreadable

const NearCopyChecksPageMaxForTest = nearCopyChecksPageMax

func NewBoundaryMaskForTest(f BoundaryMaskFieldsForTest) *boundaryMask {
	return &boundaryMask{boundary: f.Boundary, w: f.W}
}

func NewCallerKindFactsForTest(f CallerKindFactsFieldsForTest) *callerKindFacts {
	return &callerKindFacts{auth: f.Auth, code: f.Code, lateGate: f.LateGate, lateRefuses: f.LateRefuses, lateRefusesUnlisted: f.LateRefusesUnlisted, message: f.Message, name: f.Name, ownSession: f.OwnSession, refuses: f.Refuses, refusesUnlisted: f.RefusesUnlisted, services: f.Services}
}

func NewCiSupersedingRunForTest(f CiSupersedingRunFieldsForTest) *ciSupersedingRun {
	return &ciSupersedingRun{id: f.Id, outcome: f.Outcome}
}

func NewCommentThreadOptionsForTest(f CommentThreadOptionsFieldsForTest) *commentThreadOptions {
	return &commentThreadOptions{includeBlocks: f.IncludeBlocks, v2: f.V2}
}

func NewEventListOptionsForTest(f EventListOptionsFieldsForTest) *eventListOptions {
	return &eventListOptions{descending: f.Descending, limit: f.Limit}
}

func NewKeyedAnswerForTest(f KeyedAnswerFieldsForTest) *keyedAnswer {
	return &keyedAnswer{request: f.Request, w: f.W}
}

func NewLazyViewerForTest(f LazyViewerFieldsForTest) *lazyViewer {
	return &lazyViewer{caller: f.Caller, held: f.Held, viewer: f.Viewer}
}

var NewOpenAPIEmitterForTest = newOpenAPIEmitter

const NotCIResultRoleForTest = notCIResultRole

type OpenAPIEmitterForTest = openAPIEmitter

var OpenAPIEmitterRecipientAnswerForTest = (*openAPIEmitter).recipientAnswer

func OpenAPIEmitterReflectorForTest(v *openAPIEmitter) *openapi31.Reflector { return v.reflector }

var OpenAPIEmitterSchemaForTest = (*openAPIEmitter).schema

var OpenAPITimestampForTest = openAPITimestamp

var PastAnswerServeForTest = (*pastAnswer).serve

const PersonMarksLockNamespaceForTest = personMarksLockNamespace

var PersonNodeTitleTreesForTest = personNodeTitleTrees

type PersonNodesV2QueryForTest = personNodesV2Query

func PersonNodesV2QueryPageQueryForTest(v *personNodesV2Query) pageQuery { return v.pageQuery }

var PossibleDuplicateUnreadableTextForTest = possibleDuplicateUnreadableText

var PreparedArtifactUploadForTest = preparedArtifactUpload

var PreparedKeyedRequestCloseForTest = (*preparedKeyedRequest).close

const PriorityLevelsForTest = priorityLevels

const ProjectRepositoriesPatternForTest = projectRepositoriesPattern

var ProvesControllerSessionForTest = provesControllerSession

type RawFieldForTest = rawField

type RawFieldKeyOfForTest = rawFieldKeyOf

var RawFieldMatchForTest = rawFieldMatch

const ReadAttemptsForTest = readAttempts

type ReadWritesForTest = readWrites

type ReceivingBodiesForTest = receivingBodies

var ReceivingBodiesReceivedForTest = (*receivingBodies).received

type ReferenceRowV2ForTest = referenceRowV2

var RefuseChangedGrantsForTest = refuseChangedGrants

var RenderV2OpenAPIDocumentForTest = renderV2OpenAPIDocument

func RequestKeyClaimAttemptForTest(v *requestKeyClaim) int { return v.attempt }

func RequestKeyClaimLoginForTest(v *requestKeyClaim) string { return v.login }

var RequestKeyExpiredForTest = requestKeyExpired

var RequestKeyLoginForTest = requestKeyLogin

type RequestKeyReceivedForTest = requestKeyReceived

var RequestWithViewerForTest = requestWithViewer

func ResolvedCallerErrForTest(v *resolvedCaller) error { return v.err }

func ResolvedCallerHumanForTest(v *resolvedCaller) bool { return v.human }

var ResolvedViewerForTest = resolvedViewer

var ResolvesForTest = resolves

const ReviewerHasTesterForTest = reviewerHasTester

var RouteIndexEntriesForTest = routeIndexEntries

type RouteIndexForTest = routeIndex

type RouteIndexPositionForTest = routeIndexPosition

var RouteIndexV2EntriesForTest = routeIndexV2Entries

type RouteIndexV2EntryForTest = routeIndexV2Entry

type RouteIndexV2ForTest = routeIndexV2

func RouteIndexV2PageForTest(v *routeIndexV2) page[routeIndexV2Entry] { return v.page }

func RouteRefIndexForTest(v *RouteRef) int { return v.index }

func RouteRefModuleForTest(v *RouteRef) string { return v.module }

func RouteRefRowForTest(v *RouteRef) bool { return v.row }

var RouteRegistriesOfForTest = routeRegistries.of

var RouteRegistryDeclarationsForTest = (*routeRegistry).declarations

func RouteRegistryRowsForTest(v *routeRegistry) *[]func(*server) routeRow { return &v.rows }

type RunReportRecoveryForTest = runReportRecovery

func SearchStatementsMeaningSeveralForTest(v *searchStatements) string { return v.meaningSeveral }

func SearchStatementsMeaningSeveralJoinedForTest(v *searchStatements) string {
	return v.meaningSeveralJoined
}

type SeenDocumentKeyForTest = seenDocumentKey

var ServeAtCutForTest = serveAtCut

var ServerAdmittedCallerForTest = (*server).admittedCaller

func ServerAfterControllerAdmittedForTest(v *server) *func(ctx context.Context) {
	return &v.afterControllerAdmitted
}

var ServerClaimRequestKeyForTest = (*server).claimRequestKey

var ServerDeleteLegionSettingForTest = (*server).deleteLegionSetting

var ServerGateCallerRuleForTest = (*server).gateCallerRule

var ServerGateControllerRuleForTest = (*server).gateControllerRule

var ServerGateDaemonWriterForTest = (*server).gateDaemonWriter

func ServerGetAskFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) { return v.getAsk }

func ServerGetMeV2FuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.getMeV2
}

var ServerGoingPlanBackendForTest = (*server).goingPlanBackend

func ServerListInboxFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.listInbox
}

func ServerListMyRepliesFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.listMyReplies
}

var ServerNameWriteRecipientsForTest = (*server).nameWriteRecipients

var ServerPrepareKeyedRequestForTest = (*server).prepareKeyedRequest

type ServerProcessForTest = serverProcess

var ServerReadAgainWhereGrantsChangedForTest = (*server).readAgainWhereGrantsChanged

var ServerReadCommentThreadForTest = (*server).readCommentThread

var ServerReadEventRowsForTest = (*server).readEventRows

var ServerReadEventsAfterIDOnLogForTest = (*server).readEventsAfterIDOnLog

var ServerReadEventsForTest = (*server).readEvents

var ServerReadV2BodyForTest = (*server).readV2Body

var ServerRenewRequestKeyForTest = (*server).renewRequestKey

func ServerRouteStatusBeforeSummariesForTest(v *server) *func() { return &v.routeStatusBeforeSummaries }

var ServerSettleRequestKeyForTest = (*server).settleRequestKey

var ServerTransactionViewerForTest = (*server).transactionViewer

func ServerUndecidableWritesFuncForTest(v *server) func(routes []apiRoute) []string {
	return v.undecidableWrites
}

var ServerViewerAtForTest = (*server).viewerAt

func ServerWhoamiFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) { return v.whoami }

var ServerWriteRefreshedForTest = (*server).writeRefreshed

const ServiceListPrivacyStoresForTest = serviceListPrivacyStores

const SessionAnswersOldestForTest = sessionAnswersOldest

var ShapelessRoutesForTest = shapelessRoutes

var SocketMountsForTest = socketMounts

const SocketsGaugeForTest = socketsGauge

const StoredSuccessorValueForTest = storedSuccessorValue

const SuccessorRelForTest = successorRel

var SuccessorValueForTest = successorValue

type SuccessorValuesForTest = successorValues

type SuccessorValuesKeyForTest = successorValuesKey

func SuccessorValuesValuesForTest(v *successorValues) map[string][]string { return v.values }

var TakeFilePickerUploadForTest = takeFilePickerUpload

var TakeSuccessorValuesForTest = takeSuccessorValues

var UndecidedIDRoutesForTest = undecidedIDRoutes

type UserIssueStateForTest = userIssueState

var V2AsOfForTest = v2AsOf

func V2IssueListTextKeyContinuedForTest(v *v2IssueListTextKey) bool { return v.continued }

var V2ReaderSeesEveryProjectForTest = v2ReaderSeesEveryProject

const VersionCacheControlForTest = versionCacheControl

var WholeDurationUnitsForTest = wholeDurationUnits

var WithReadViewerForTest = withReadViewer

const WorkflowRecordTypesSQLForTest = workflowRecordTypesSQL

var WriteErrorAtForTest = writeErrorAt

var WriteErrorForTest = writeError

var WriteEventCaptureFinishForTest = (*writeEventCapture).finish

type WriteEventCaptureForTest = writeEventCapture

func WriteEventCaptureIdsForTest(v *writeEventCapture) []int64 { return v.ids }

func WriteEventCaptureObserveFuncForTest(v *writeEventCapture) func(id int64) { return v.observe }

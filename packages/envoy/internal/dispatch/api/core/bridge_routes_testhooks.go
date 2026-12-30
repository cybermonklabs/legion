//go:build testhooks

package core

import (
	"bytes"
	"context"

	"net/http"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ActorInputForTest = ActorInput

var AnswerNotModifiedForTest = AnswerNotModified

var ApiRouteRichRefusalsForTest = ApiRoute.RichRefusals

func ApiRouteStoresNothingForTest(v *ApiRoute) bool { return v.StoresNothing }

var ApiRouteTagsItsAnswersForTest = ApiRoute.TagsItsAnswers

func ArtifactUploadInputContentForTest(v *artifactUploadInput) []byte { return v.content }

func ArtifactUploadPreparationErrForTest(v *ArtifactUploadPreparation) error { return v.Err }

type ArtifactUploadPreparationForTest = ArtifactUploadPreparation

func ArtifactUploadPreparationInputForTest(v *ArtifactUploadPreparation) *artifactUploadInput {
	return &v.Input
}

const AsOfCallerForTest = AsOfCallerForAPI

const AsOfMemberReadsForTest = AsOfMemberReadsForAPI

var AttachEventTreesForTest = AttachEventTrees

func BindRequestKeyRecoveryForTest[T RecoveryPoint](ctx context.Context, tx pgx.Tx, point T) error {
	return BindRequestKeyRecovery[T](ctx, tx, point)
}

var BrokerAccountRefusalsForTest = brokerAccountRefusals

type BrokerCallForTest = BrokerCall

var BrokerLookupCallForTest = BrokerLookupCall

const BrokerNotFoundCodeForTest = brokerNotFoundCode

type BrokerRefusalV2ForTest = brokerRefusalV2

const CallerAuthorForTest = CallerAuthorForAPI

const CallerIssueCloserForTest = CallerIssueCloserForAPI

const CallerIssueCreatorForTest = CallerIssueCreatorForAPI

func CallerKindFactsAuthForTest(v *CallerKindFacts) string { return v.Auth }

type CallerKindFactsFieldsForTest struct {
	Auth                string
	Code                apicode.Code
	LateGate            func(s *Server, route ApiRoute, next http.HandlerFunc) http.HandlerFunc
	LateRefuses         CallerRefusal
	LateRefusesUnlisted bool
	Message             string
	Name                string
	OwnSession          bool
	Refuses             CallerRefusal
	RefusesUnlisted     bool
	Services            ServiceList
}

type CallerKindFactsForTest = CallerKindFacts

var CallerKindFactsLacksForTest = CallerKindFacts.Lacks

func CallerKindFactsLateGateForTest(v *CallerKindFacts) func(s *Server, route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return v.LateGate
}

func CallerKindFactsLateRefusesForTest(v *CallerKindFacts) CallerRefusal { return v.LateRefuses }

func CallerKindFactsLateRefusesUnlistedForTest(v *CallerKindFacts) bool { return v.LateRefusesUnlisted }

func CallerKindFactsNameForTest(v *CallerKindFacts) string { return v.Name }

func CallerKindFactsOwnSessionForTest(v *CallerKindFacts) bool { return v.OwnSession }

func CallerKindFactsOwnSessionOfForTest(v CallerKindFacts) bool { return v.OwnSession }

func CallerKindFactsPathForTest(v *CallerKindFacts) string { return v.Path }

func CallerKindFactsScopeRefusesForTest(v *CallerKindFacts) CallerRefusal { return v.ScopeRefuses }

func CallerKindFactsSocketGateForTest(v *CallerKindFacts) func(s *Server, next http.HandlerFunc) http.HandlerFunc {
	return v.SocketGate
}

const CallerPageOrBrokerTokenForTest = callerPageOrBrokerToken

const CallerProjectControllerForTest = CallerProjectControllerForAPI

const CallerSettingsForTest = CallerSettingsForAPI

const CallerSignInApproveForTest = CallerSignInApproveForAPI

const CallerSignInPersonForTest = CallerSignInPersonForAPI

const CallerSubscriptionRemoverForTest = CallerSubscriptionRemoverForAPI

const CallerTaskExecutionDaemonForTest = CallerTaskExecutionDaemonForAPI

const CallerTaskReleaseForTest = CallerTaskReleaseForAPI

const CallerThePersonForTest = CallerThePersonForAPI

const CallerUndeclaredForTest = CallerUndeclaredForAPI

const CanonicalWriteValueHeaderForTest = canonicalWriteValueHeader

type CiSupersedingRunFieldsForTest struct {
	Id      int64
	Outcome ciSupersession
}

func CloseCheckReadRefusalForTest(v *CloseCheckRead) error { return v.Refusal }

var DeclaredSocketForTest = DeclaredSocket

var DeclaresMemberForTest = DeclaresMember

var DeliverWriteAnswerForTest = deliverWriteAnswer

const DocumentSocketPatternForTest = DocumentSocketPattern

const DownloadCacheControlForTest = downloadCacheControl

var ErrNoRequestViewerForTest = ErrNoRequestViewer

var ErrViewerCallerMismatchForTest = errViewerCallerMismatch

var EventDisplayTextsForTest = eventDisplayTexts

const EventFromForTest = eventFrom

type EventListOptionsFieldsForTest struct {
	Descending bool
	Limit      int
}

var GzipListAnswerForTest = gzipListAnswer

func HeldRequestKeyStatusForTest(v *HeldRequestKey) **int { return &v.Status }

var HeldRequestKeyStoredSuccessForTest = HeldRequestKey.StoredSuccess

type IdRouteForTest = IdRoute

var IfNoneMatchMatchesForTest = IfNoneMatchMatches

func KeyedAnswerBodyForTest(v *KeyedAnswer) *bytes.Buffer { return &v.Body }

var KeyedAnswerDeliverForTest = (*KeyedAnswer).Deliver

type KeyedAnswerFieldsForTest struct {
	Request *http.Request
	W       http.ResponseWriter
}

var KeyedAnswerFinalStatusForTest = (*KeyedAnswer).FinalStatus

func KeyedAnswerPassedForTest(v *KeyedAnswer) bool { return v.Passed }

func KeyedAnswerRecipientsForTest(v *KeyedAnswer) *model.WriteRecipients { return v.Recipients }

const KeyedBookkeepingForTest = KeyedBookkeeping

const KindLogForTest = KindLogForAPI

type LazyViewerFieldsForTest struct {
	Caller model.Actor
	Held   bool
	Viewer model.Viewer
}

func LazyViewerViewerForTest(v *LazyViewer) model.Viewer { return v.Viewer }

var MarkCISupersessionForTest = markCISupersession

const NearCopyChecksPageMaxForTest = NearCopyChecksPageMax

func NewCallerKindFactsForTest(f CallerKindFactsFieldsForTest) *CallerKindFacts {
	return &CallerKindFacts{Auth: f.Auth, code: f.Code, LateGate: f.LateGate, LateRefuses: f.LateRefuses, LateRefusesUnlisted: f.LateRefusesUnlisted, Message: f.Message, Name: f.Name, OwnSession: f.OwnSession, Refuses: f.Refuses, RefusesUnlisted: f.RefusesUnlisted, Services: f.Services}
}

func NewCiSupersedingRunForTest(f CiSupersedingRunFieldsForTest) *ciSupersedingRun {
	return &ciSupersedingRun{Id: f.Id, outcome: f.Outcome}
}

func NewEventListOptionsForTest(f EventListOptionsFieldsForTest) *EventListOptions {
	return &EventListOptions{Descending: f.Descending, Limit: f.Limit}
}

func NewKeyedAnswerForTest(f KeyedAnswerFieldsForTest) *KeyedAnswer {
	return &KeyedAnswer{Request: f.Request, W: f.W}
}

func NewLazyViewerForTest(f LazyViewerFieldsForTest) *LazyViewer {
	return &LazyViewer{Caller: f.Caller, held: f.Held, Viewer: f.Viewer}
}

func NewPageForTest[T any](items []T, total int, query PageQuery) Page[T] {
	return NewPage[T](items, total, query)
}

const NotCIResultRoleForTest = notCIResultRole

var PastAnswerServeForTest = (*PastAnswer).Serve

const PersonMarksLockNamespaceForTest = personMarksLockNamespace

var PersonNodeTitleTreesForTest = PersonNodeTitleTrees

var PreparedArtifactUploadForTest = preparedArtifactUpload

const PriorityLevelsForTest = priorityLevels

type PrioritySideForTest = PrioritySide

const ProjectRepositoriesPatternForTest = projectRepositoriesPattern

type ReceivingBodiesForTest = ReceivingBodies

var ReceivingBodiesReceivedForTest = (*ReceivingBodies).Received

var RefuseChangedGrantsForTest = refuseChangedGrants

func RequestKeyClaimAttemptForTest(v *RequestKeyClaim) int { return v.Attempt }

func RequestKeyClaimLoginForTest(v *RequestKeyClaim) string { return v.Login }

var RequestWithViewerForTest = RequestWithViewer

func ResolvedCallerErrForTest(v *ResolvedCaller) error { return v.Err }

func ResolvedCallerHumanForTest(v *ResolvedCaller) bool { return v.Human }

var ResolvedViewerForTest = ResolvedViewer

var ResolvesForTest = Resolves

const ReviewerHasTesterForTest = reviewerHasTester

type RouteIndexV2EntryForTest = RouteIndexV2Entry

func RouteRefIndexForTest(v *RouteRef) int { return v.Index }

func RouteRefModuleForTest(v *RouteRef) string { return v.Module }

func RouteRefRowForTest(v *RouteRef) bool { return v.Row }

var RouteRegistriesOfForTest = RouteRegistries.Of

var RouteRegistryDeclarationsForTest = (*routeRegistry).declarations

func RouteRegistryRowsForTest(v *routeRegistry) *[]func(*Server) RouteRow { return &v.rows }

type RunReportRecoveryForTest = RunReportRecovery

type CommentRecoveryForTest = commentRecovery

type UploadRecoveryForTest = uploadRecovery

type SeenDocumentKeyForTest = seenDocumentKey

var ServerCallerReadsRowForTest = (*Server).CallerReadsRow

var ServerGateDaemonWriterForTest = (*Server).gateDaemonWriter

var ServerReadEventsAfterIDOnLogForTest = (*Server).readEventsAfterIDOnLog

const ServiceListPrivacyStoresForTest = serviceListPrivacyStores

var SnapshotViewerOfForTest = SnapshotViewerOf

var SocketMountsForTest = SocketMounts

const StoredSuccessorValueForTest = StoredSuccessorValue

const SuccessorRelForTest = SuccessorRel

var SuccessorValueForTest = SuccessorValue

type SuccessorValuesForTest = SuccessorValues

type SuccessorValuesKeyForTest = SuccessorValuesKey

func SuccessorValuesValuesForTest(v *SuccessorValues) map[string][]string { return v.Values }

type UserIssueStateForTest = UserIssueState

var V2AsOfForTest = v2AsOf

var V2IssueListTextKeyNameForTest = v2IssueListTextKey.Name

var V2ReaderSeesEveryProjectForTest = v2ReaderSeesEveryProject

const VersionCacheControlForTest = VersionCacheControl

var WholeDurationUnitsForTest = WholeDurationUnits

var WithReadViewerForTest = withReadViewer

var WriteErrorAtForTest = writeErrorAt

var WriteEventCaptureFinishForTest = (*writeEventCapture).finish

type WriteEventCaptureForTest = writeEventCapture

func WriteEventCaptureIdsForTest(v *writeEventCapture) []int64 { return v.ids }

func WriteEventCaptureObserveFuncForTest(v *writeEventCapture) func(id int64) { return v.observe }

const EventColumnsForTest = eventColumns

func EventSightSeesUnknownReplySourceForTest(sight EventSight, sees func() bool) EventSight {
	sight.seesUnknownReplySource = sees
	return sight
}

const ReadableItemsStatementForTest = readableItemsStatement

func ServerStoreViewerForTest(s *Server) func(context.Context) (*store.PreparedViewer, error) {
	return s.storeViewer
}

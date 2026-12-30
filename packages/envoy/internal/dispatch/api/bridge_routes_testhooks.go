//go:build testhooks

package api

import (
	"context"
	"io"
	"net/http"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerLessNamesForTest = answerLessNames

const AsOfCallerRowForTest = asOfCallerRow

const AsOfCallerV2RowForTest = asOfCallerV2Row

const AsOfMemberReadsRowForTest = asOfMemberReadsRow

const AsOfMemberReadsV2RowForTest = asOfMemberReadsV2Row

const AsOfUnsetForTest = asOfUnset

const BodyNoneForTest = bodyNone

type BoundaryMaskFieldsForTest struct {
	Boundary []byte
	W        io.Writer
}

var BoundaryMaskFlushForTest = (*boundaryMask).flush

var BrokerDecisionCallForTest = brokerDecisionCall

var BrokerDismissalCallForTest = brokerDismissalCall

var BrokerGrantsCallForTest = brokerGrantsCall

var BrokerMachineLoginsCallForTest = brokerMachineLoginsCall

var BrokerPendingCallForTest = brokerPendingCall

var BrokerRevokeGrantCallForTest = brokerRevokeGrantCall

var BrokerRevokeMachineLoginCallForTest = brokerRevokeMachineLoginCall

var BrokerRevokeSignInCallForTest = brokerRevokeSignInCall

var BrokerSignInsCallForTest = brokerSignInsCall

var BuildGoingCatalogueWithForTest = buildGoingCatalogueWith

var CallerKindNameForTest = callerKindName

var CallerRuleAlternativeForTest = callerRuleAlternative

var CallerRuleRefusalsForTest = callerRuleRefusals

type CommentThreadOptionsFieldsForTest struct {
	IncludeBlocks bool
	V2            bool
}

var ComposedRoutesForTest = composedRoutes

const DocumentOwnerNoneForTest = documentOwnerNone

type DocumentSocketForTest = documentSocket

var EventLogRecordVisibilityForTest = eventLogRecordVisibility

const GitHubRequestsMetricForTest = gitHubRequestsMetric

const HorizonLagSecondsForTest = horizonLagSeconds

const HorizonObserveEveryForTest = horizonObserveEvery

const IncludedPageMaxForTest = includedPageMax

func KeptNameIdForTest(v *keptName) string { return v.id }

func KeptNameKindForTest(v *keptName) string { return v.kind }

var KeptNamesReadableQueryForTest = keptNamesReadableQuery

func KeptPlaceNamesForTest(v *keptPlace) []keptName { return v.names }

var KeptPlacesOfForTest = keptPlacesOf

const KeyedLeaseRenewalForTest = keyedLeaseRenewal

var LinkSuccessorForTest = linkSuccessor

const MaintenanceSweepBatchForTest = maintenanceSweepBatch

var MarkPathIDHiddenForTest = markPathIDHidden

type MarkStaleV2ForTest = markStaleV2

var MaskedBoundaryForTest = maskedBoundary

var MisnamedAbsentPanicsForTest = &misnamedAbsentPanics

const NearCopyCheckUnrecordedUnreadableForTest = nearCopyCheckUnrecordedUnreadable

func NewBoundaryMaskForTest(f BoundaryMaskFieldsForTest) *boundaryMask {
	return &boundaryMask{boundary: f.Boundary, w: f.W}
}

func NewCommentThreadOptionsForTest(f CommentThreadOptionsFieldsForTest) *commentThreadOptions {
	return &commentThreadOptions{includeBlocks: f.IncludeBlocks, v2: f.V2}
}

var NewOpenAPIEmitterForTest = newOpenAPIEmitter

type OpenAPIEmitterForTest = openAPIEmitter

var OpenAPIEmitterRecipientAnswerForTest = (*openAPIEmitter).recipientAnswer

func OpenAPIEmitterReflectorForTest(v *openAPIEmitter) *openapi31.Reflector { return v.reflector }

var OpenAPIEmitterSchemaForTest = (*openAPIEmitter).schema

var OpenAPITimestampForTest = openAPITimestamp

type PersonNodesV2QueryForTest = personNodesV2Query

func PersonNodesV2QueryPageQueryForTest(v *personNodesV2Query) core.PageQuery { return v.PageQuery }

var PossibleDuplicateUnreadableTextForTest = possibleDuplicateUnreadableText

var PreparedKeyedRequestCloseForTest = (*preparedKeyedRequest).close

var ProvesControllerSessionForTest = provesControllerSession

type RawFieldForTest = rawField

type RawFieldKeyOfForTest = rawFieldKeyOf

var RawFieldMatchForTest = rawFieldMatch

const ReadAttemptsForTest = readAttempts

type ReadWritesForTest = readWrites

type ReferenceRowV2ForTest = referenceRowV2

var RenderV2OpenAPIDocumentForTest = renderV2OpenAPIDocument

var RequestKeyExpiredForTest = requestKeyExpired

type RequestKeyReceivedForTest = requestKeyReceived

var RouteIndexEntriesForTest = routeIndexEntries

type RouteIndexForTest = routeIndex

type RouteIndexPositionForTest = routeIndexPosition

var RouteIndexV2EntriesForTest = routeIndexV2Entries

type RouteIndexV2ForTest = routeIndexV2

func RouteIndexV2PageForTest(v *routeIndexV2) core.Page[core.RouteIndexV2Entry] { return v.Page }

var ServeAtCutForTest = serveAtCut

var ServerAdmittedCallerForTest = (*server).AdmittedCaller

func ServerAfterControllerAdmittedForTest(v *server) *func(ctx context.Context) {
	return &v.AfterControllerAdmitted
}

var ServerClaimRequestKeyForTest = (*server).claimRequestKey

var ServerDeleteLegionSettingForTest = (*server).deleteLegionSetting

var ServerGateCallerRuleForTest = (*server).gateCallerRule

var ServerGateControllerRuleForTest = (*server).gateControllerRule

func ServerGetAskFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) { return v.getAsk }

func ServerGetMeV2FuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.getMeV2
}

var ServerGoingPlanBackendForTest = (*server).GoingPlanBackend

func ServerListInboxFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.listInbox
}

func ServerListMyRepliesFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.listMyReplies
}

var ServerNameWriteRecipientsForTest = (*server).NameWriteRecipients

var ServerPrepareKeyedRequestForTest = (*server).prepareKeyedRequest

type ServerProcessForTest = serverProcess

var ServerReadAgainWhereGrantsChangedForTest = (*server).readAgainWhereGrantsChanged

var ServerReadCommentThreadForTest = (*server).readCommentThread

var ServerReadEventRowsForTest = (*server).ReadEventRows

var ServerReadEventsAfterIDOnLogForTest = (*server).ReadEventsAfterIDOnLog

var ServerReadEventsForTest = (*server).ReadEvents

var ServerReadV2BodyForTest = (*server).readV2Body

var ServerRenewRequestKeyForTest = (*server).renewRequestKey

func ServerRouteStatusBeforeSummariesForTest(v *server) *func() { return &v.RouteStatusBeforeSummaries }

var ServerSettleRequestKeyForTest = (*server).settleRequestKey

var ServerTransactionViewerForTest = (*server).TransactionViewer

func ServerUndecidableWritesFuncForTest(v *server) func(routes []core.ApiRoute) []string {
	return v.undecidableWrites
}

var ServerViewerAtForTest = (*server).ViewerAt

func ServerWhoamiFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) { return v.whoami }

var ServerWriteRefreshedForTest = (*server).WriteRefreshed

const SessionAnswersOldestForTest = sessionAnswersOldest

var ShapelessRoutesForTest = shapelessRoutes

const SocketsGaugeForTest = socketsGauge

var TakeFilePickerUploadForTest = takeFilePickerUpload

var TakeSuccessorValuesForTest = takeSuccessorValues

var UndecidedIDRoutesForTest = undecidedIDRoutes

const WorkflowRecordTypesSQLForTest = workflowRecordTypesSQL

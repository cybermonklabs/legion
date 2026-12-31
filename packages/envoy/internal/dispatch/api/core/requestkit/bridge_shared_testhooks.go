//go:build testhooks

package requestkit

import (
	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AllowedStepForTest = AllowedStep

const AuthSecondsMetricForTest = authSecondsMetric

const BodyNoneForTest = BodyNone

var CallerRuleAuthForTest = CallerRuleAuth

var CallerRuleScopesForTest = CallerRuleScopes

type CapabilityCheckAnswerForTest = CapabilityCheckAnswer

func CommandCallStandInsForTest(v *CommandCall) []core.StandIn { return v.StandIns }

var DocumentSocketPathForTest = DocumentSocketPath

const GapInputNotDeclaredForTest = gapInputNotDeclared

func HandlerRefusalCodeForTest(v *HandlerRefusal) string { return v.Code }

type HandlerRefusalFieldsForTest struct {
	Code    string
	Message string
	Status  int
}

type HandlerRefusalForTest = HandlerRefusal

func HandlerRefusalStatusForTest(v *HandlerRefusal) int { return v.Status }

var HeldV2AnswersForTest = &HeldV2Answers

var HoldsForForTest = HoldsFor

type HubClockOfFieldsForTest struct {
	Clock clock.Clock
}

const KeyedBodyInMemoryForTest = keyedBodyInMemory

type LayerJudgementForTest = LayerJudgement

func LayerJudgementInputRefusalForTest(v *LayerJudgement) error { return v.InputRefusal }

func LayerJudgementRefusalForTest(v *LayerJudgement) error { return v.Refusal }

const ListAnswerCacheBytesForTest = ListAnswerCacheBytes

var MountRowForTest = MountRow

func NewHandlerRefusalForTest(f HandlerRefusalFieldsForTest) *HandlerRefusal {
	return &HandlerRefusal{Code: f.Code, Message: f.Message, Status: f.Status}
}

func NewHubClockOfForTest(f HubClockOfFieldsForTest) *HubClockOf {
	return &HubClockOf{Clock: f.Clock}
}

var NewListAnswerCacheForTest = NewListAnswerCache

func NewPlannedStepForTest(f PlannedStepFieldsForTest) *PlannedStep {
	return &PlannedStep{Body: f.Body, Path: f.Path, Route: f.Route, Values: f.Values}
}

func PlannedStepBodyForTest(v *PlannedStep) *[]byte { return &v.Body }

func PlannedStepCallForTest(v *PlannedStep) *CommandCall { return &v.Call }

type PlannedStepFieldsForTest struct {
	Body   []byte
	Path   string
	Route  *core.ApiRoute
	Values core.StepPath
}

type PlannedStepForTest = PlannedStep

func PlannedStepPathForTest(v *PlannedStep) *string { return &v.Path }

func PlannedStepRouteForTest(v *PlannedStep) *core.ApiRoute { return v.Route }

var ReadKeyedBodyForTest = readKeyedBody

var ReadsDocumentByIDForTest = ReadsDocumentByID

const RoomReadIntervalForTest = RoomReadInterval

var RouteMountedAtForTest = RouteMountedAt

var ServedAtForTest = ServedAt

var PossibleDuplicateUnreadableTextForTest = possibleDuplicateUnreadableText

func KeptPlaceNamesOfForTest(p KeptPlace) []KeptName { return p.Names }

func KeptNameKindOfForTest(n KeptName) string { return n.Kind }

func KeptNameIdOfForTest(n KeptName) string { return n.Id }

var AnswerLessNamesForTest = AnswerLessNames

var StepAnswerOfForTest = StepAnswerOf

const StoredProblemRepresentationForTest = storedProblemRepresentation

var UnionMemberForTest = UnionMember

var WithAPIVersionForTest = withAPIVersion

var WithDecodedV2ForTest = WithDecodedV2

var WithMountForTest = WithMount

var WriteRequestFieldsForTest = writeRequestFields

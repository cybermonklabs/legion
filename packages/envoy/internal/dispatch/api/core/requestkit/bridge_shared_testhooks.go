//go:build testhooks

package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AuthSecondsMetricForTest = authSecondsMetric

var CallerRuleAuthForTest = CallerRuleAuth

var CallerRuleScopesForTest = CallerRuleScopes

func HandlerRefusalCodeForTest(v *HandlerRefusal) string { return v.Code }

type HandlerRefusalFieldsForTest struct {
	Code    string
	Message string
	Status  int
}

type HandlerRefusalForTest = HandlerRefusal

func HandlerRefusalStatusForTest(v *HandlerRefusal) int { return v.Status }

// HoldsForForTest asks of a request with no header.
func HoldsForForTest(rule routing.AuthorityRule, decoded *core.V2Request) bool {
	return HoldsFor(rule, nil, decoded)
}

const KeyedBodyInMemoryForTest = KeyedBodyInMemory

type LayerJudgementForTest = LayerJudgement

func LayerJudgementRefusalForTest(v *LayerJudgement) error { return v.Refusal }

const ListAnswerCacheBytesForTest = ListAnswerCacheBytes

var MountRowForTest = MountRow

func NewHandlerRefusalForTest(f HandlerRefusalFieldsForTest) *HandlerRefusal {
	return &HandlerRefusal{Code: f.Code, Message: f.Message, Status: f.Status}
}

var NewListAnswerCacheForTest = NewListAnswerCache

var ReadKeyedBodyForTest = readKeyedBody

var ReadsDocumentByIDForTest = ReadsDocumentByID

const RoomReadIntervalForTest = RoomReadInterval

const DefaultSocketCheckBoundForTest = DefaultSocketCheckBound

var ServedAtForTest = ServedAt

var PossibleDuplicateUnreadableTextForTest = possibleDuplicateUnreadableText

func KeptPlaceNamesOfForTest(p KeptPlace) []KeptName { return p.Names }

func KeptNameKindOfForTest(n KeptName) string { return n.Kind }

func KeptNameIdOfForTest(n KeptName) string { return n.Id }

var AnswerLessNamesForTest = AnswerLessNames

const StoredProblemRepresentationForTest = storedProblemRepresentation

var UnionMemberForTest = UnionMember

var WithDecodedV2ForTest = WithDecodedV2

var WithMountForTest = WithMount

var WriteRequestFieldsForTest = writeRequestFields

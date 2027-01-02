//go:build testhooks

package wirekit

import (
	"encoding/json"

	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AmbiguousIDErrorForTest = AmbiguousIDError

const ApiV1ForTest = ApiV1

const ApiV2ForTest = ApiV2

type ApiVersionForTest = ApiVersion

var AskRewriteBoundForTest = AskRewriteBound

type BroadcastExclusionForTest = BroadcastExclusion

type BroadcastRecoveryForTest = BroadcastRecovery

type CommentInputForTest = CommentInput

const CompressedEncodingForTest = CompressedEncoding

const CompressibleMinimumForTest = CompressibleMinimum

var EncodeListAnswerForTest = EncodeListAnswer

var ErrRequestKeyTakenOverForTest = ErrRequestKeyTakenOver

var ErrorfForTest = Errorf

var JsonBodyLimitForTest = JsonBodyLimit

const KeyedAnswerKeptForTest = KeyedAnswerKept

var KeyedBodyCloseForTest = (*KeyedBody).Close

type LegionOutageRecordForTest = LegionOutageRecord

var LegionProjectOfForTest = LegionProjectOf

type ListAnswerBytesForTest = ListAnswerBytes

var ListAnswerCacheAnsweredForTest = (*ListAnswerCache).answered

type LoneCRWarnerForTest = LoneCRWarner

const MaxJSONRequestBytesForTest = MaxJSONRequestBytes

var MembersDeclaredByForTest = routing.MembersDeclaredBy

type MessageRecoveryForTest = MessageRecovery

func NewReceivingKeyForTest(f ReceivingKeyFieldsForTest) *ReceivingKey {
	return &ReceivingKey{Key: f.Key, Login: f.Login}
}

func NewRequestKeyClaimForTest(f RequestKeyClaimFieldsForTest) *RequestKeyClaim {
	return &RequestKeyClaim{Attempt: f.Attempt, CreatedAt: f.CreatedAt, Key: f.Key, Login: f.Login}
}

func NewResolvedCallerForTest(f ResolvedCallerFieldsForTest) *ResolvedCaller {
	return &ResolvedCaller{Actor: f.Actor, Err: f.Err, Human: f.Human}
}

func NewV2RequestForTest(f V2RequestFieldsForTest) *V2Request {
	return &V2Request{Body: f.Body, BodyRead: f.BodyRead, Members: f.Members, Raw: f.Raw}
}

const OptionUnlinkChildrenForTest = OptionUnlinkChildren

type PageForTest[T any] = Page[T]

type PageQueryForTest = PageQuery

type QueryerForTest = Queryer

var ReceivingBodiesStartForTest = (*ReceivingBodies).Start

type ReceivingKeyFieldsForTest struct {
	Key   string
	Login string
}

var ReplayKeptMembersForTest = ReplayKeptMembers

func RequestKeyClaimCreatedAtForTest(v *RequestKeyClaim) *time.Time { return &v.CreatedAt }

type RequestKeyClaimFieldsForTest struct {
	Attempt   int
	CreatedAt time.Time
	Key       string
	Login     string
}

type RequestKeyClaimForTest = RequestKeyClaim

type RequestKeyClaimKeyForTest = RequestKeyClaimKey

func ResolvedCallerActorForTest(v *ResolvedCaller) *model.Actor { return &v.Actor }

type ResolvedCallerFieldsForTest struct {
	Actor model.Actor
	Err   error
	Human bool
}

type ResolvedCallerForTest = ResolvedCaller

type ResolvedCallerKeyForTest = ResolvedCallerKey

type RouteShapeForTest = RouteShape

type StatusChangeAnswerForTest = StatusChangeAnswer

type StatusChangeEntryForTest = StatusChangeEntry

type StatusChangeRecoveryForTest = StatusChangeRecovery

type StepPathForTest = StepPath

var SuccessorIsForTest = SuccessorIs

var TestHookV2PatternForTest = TestHookV2Pattern

func V2QueryForTest[T any](r *http.Request) T { return V2Query[T](r) }

type V2RequestFieldsForTest struct {
	Body     any
	BodyRead bool
	Members  map[string]json.RawMessage
	Raw      []byte
}

type V2RequestForTest = V2Request

var VersionPrefixForTest = VersionPrefix

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const RequestKeyAgentTokenForTest = requestKeyAgentToken

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type KeySettlementForTest = KeySettlement

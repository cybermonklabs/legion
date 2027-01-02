//go:build testhooks

package core

import (
	"crypto/cipher"
	"encoding/json"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// These names go when their last user names them in core/wirekit.
type (
	AmbiguousIDErrorForTest           = wirekit.AmbiguousIDErrorForTest
	ApiVersionForTest                 = wirekit.ApiVersionForTest
	BroadcastExclusionForTest         = wirekit.BroadcastExclusionForTest
	BroadcastRecoveryForTest          = wirekit.BroadcastRecoveryForTest
	CommentInputForTest               = wirekit.CommentInputForTest
	CreateMessageInputForTest         = wirekit.CreateMessageInputForTest
	EditLostErrorForTest              = wirekit.EditLostErrorForTest
	GoingAnswerItemsFieldsForTest     = wirekit.GoingAnswerItemsFieldsForTest
	KeySettlementForTest              = wirekit.KeySettlementForTest
	LegionOutageRecordForTest         = wirekit.LegionOutageRecordForTest
	ListAnswerBytesForTest            = wirekit.ListAnswerBytesForTest
	ListAnswerKeyFieldsForTest        = wirekit.ListAnswerKeyFieldsForTest
	LogPageForTest[T any]             = wirekit.LogPageForTest[T]
	LoneCRWarnerForTest               = wirekit.LoneCRWarnerForTest
	MessageRecoveryForTest            = wirekit.MessageRecoveryForTest
	MountKeyForTest                   = wirekit.MountKeyForTest
	PageForTest[T any]                = wirekit.PageForTest[T]
	PageQueryForTest                  = wirekit.PageQueryForTest
	QueryerForTest                    = wirekit.QueryerForTest
	QuestionMapTagStateForTest        = wirekit.QuestionMapTagStateForTest
	ReceivingBodiesForTest            = wirekit.ReceivingBodiesForTest
	ReceivingKeyFieldsForTest         = wirekit.ReceivingKeyFieldsForTest
	RecoverableWriteFieldsForTest     = wirekit.RecoverableWriteFieldsForTest
	RequestKeyClaimFieldsForTest      = wirekit.RequestKeyClaimFieldsForTest
	RequestKeyClaimForTest            = wirekit.RequestKeyClaimForTest
	RequestKeyClaimKeyForTest         = wirekit.RequestKeyClaimKeyForTest
	ResolvedCallerFieldsForTest       = wirekit.ResolvedCallerFieldsForTest
	ResolvedCallerForTest             = wirekit.ResolvedCallerForTest
	ResolvedCallerKeyForTest          = wirekit.ResolvedCallerKeyForTest
	RouteShapeForTest                 = wirekit.RouteShapeForTest
	RunReportRecoveryForTest          = wirekit.RunReportRecoveryForTest
	ServerQuestionsStateFieldsForTest = wirekit.ServerQuestionsStateFieldsForTest
	ShapedMessageForTest              = wirekit.ShapedMessageForTest
	StatusChangeAnswerForTest         = wirekit.StatusChangeAnswerForTest
	StatusChangeEntryForTest          = wirekit.StatusChangeEntryForTest
	StatusChangeMoveForTest           = wirekit.StatusChangeMoveForTest
	StatusChangeRecoveryForTest       = wirekit.StatusChangeRecoveryForTest
	StepPathForTest                   = wirekit.StepPathForTest
	TransactionBoundKeyForTest        = wirekit.TransactionBoundKeyForTest
	V2RequestFieldsForTest            = wirekit.V2RequestFieldsForTest
	V2RequestForTest                  = wirekit.V2RequestForTest
)

const (
	ApiV1ForTest                  = wirekit.ApiV1ForTest
	ApiV2ForTest                  = wirekit.ApiV2ForTest
	CompressedEncodingForTest     = wirekit.CompressedEncodingForTest
	CompressibleMinimumForTest    = wirekit.CompressibleMinimumForTest
	KeyAnsweredForTest            = wirekit.KeyAnsweredForTest
	KeyedAnswerKeptForTest        = wirekit.KeyedAnswerKeptForTest
	KeyedBodyMaxForTest           = wirekit.KeyedBodyMaxForTest
	KeyedBookkeepingForTest       = wirekit.KeyedBookkeepingForTest
	ListAnswerEntryBytesForTest   = wirekit.ListAnswerEntryBytesForTest
	MaxArtifactBlobSizeForTest    = wirekit.MaxArtifactBlobSizeForTest
	MaxJSONRequestBytesForTest    = wirekit.MaxJSONRequestBytesForTest
	OptionUnlinkChildrenForTest   = wirekit.OptionUnlinkChildrenForTest
	QuestionMapETagPrefixForTest  = wirekit.QuestionMapETagPrefixForTest
	RequestKeyAgentTokenForTest   = wirekit.RequestKeyAgentTokenForTest
	ServerTransactionBoundForTest = wirekit.ServerTransactionBoundForTest
	ServiceLoginPrefixForTest     = wirekit.ServiceLoginPrefix
	StoredOwnRefusalForTest       = wirekit.StoredOwnRefusalForTest
	StoredSuccessorValueForTest   = wirekit.StoredSuccessorValueForTest
	SuccessorRelForTest           = wirekit.SuccessorRelForTest
)

var (
	AskRewriteBoundForTest               = wirekit.AskRewriteBoundForTest
	DeclaresMemberForTest                = wirekit.DeclaresMemberForTest
	DecodedV2ForTest                     = wirekit.DecodedV2ForTest
	EncodeListAnswerForTest              = wirekit.EncodeListAnswerForTest
	ErrJSONTooLargeForTest               = wirekit.ErrJSONTooLargeForTest
	ErrRequestKeyTakenOverForTest        = wirekit.ErrRequestKeyTakenOverForTest
	ErrTransactionPastBoundForTest       = wirekit.ErrTransactionPastBoundForTest
	ErrorfForTest                        = wirekit.ErrorfForTest
	IfNoneMatchMatchesForTest            = wirekit.IfNoneMatchMatchesForTest
	JSONBodyHoldsNULRefusal              = wirekit.JSONBodyHoldsNULRefusal
	JsonBodyLimitForTest                 = wirekit.JsonBodyLimitForTest
	KeyedBodyCloseForTest                = wirekit.KeyedBodyCloseForTest
	LegionProjectOfForTest               = wirekit.LegionProjectOfForTest
	LimitToTransactionBoundForTest       = wirekit.LimitToTransactionBoundForTest
	ListAnswerCacheAnsweredForTest       = wirekit.ListAnswerCacheAnsweredForTest
	ListAnswerCacheKeepForTest           = wirekit.ListAnswerCacheKeepForTest
	MembersDeclaredByForTest             = wirekit.MembersDeclaredByForTest
	MissingRowV1ForTest                  = wirekit.MissingRowV1ForTest
	PlanHeldReferencesForTest            = wirekit.PlanHeldReferencesForTest
	QuestionMapETagSealOpenOpaqueForTest = wirekit.QuestionMapETagSealOpenOpaqueForTest
	QuestionMapETagSealSealForTest       = wirekit.QuestionMapETagSealSealForTest
	ReceivingBodiesReceivedForTest       = wirekit.ReceivingBodiesReceivedForTest
	ReceivingBodiesStartForTest          = wirekit.ReceivingBodiesStartForTest
	RefPrefixAmbiguousRefusalForTest     = wirekit.RefPrefixAmbiguousRefusalForTest
	ReplayKeptMembersForTest             = wirekit.ReplayKeptMembersForTest
	ReplayedBodyForTest                  = wirekit.ReplayedBodyForTest
	RequestKeyLoginForTest               = wirekit.RequestKeyLoginForTest
	RequestSessionForTest                = wirekit.RequestSessionForTest
	ResolvesForTest                      = wirekit.ResolvesForTest
	SettingsScopeForTest                 = wirekit.SettingsScopeForTest
	SuccessorIsForTest                   = wirekit.SuccessorIsForTest
	TestHookV2PatternForTest             = wirekit.TestHookV2PatternForTest
	V2AsOfForTest                        = wirekit.V2AsOfForTest
	V2BodyArmForTest                     = wirekit.V2BodyArmForTest
	V2PersonScopeForTest                 = wirekit.V2PersonScopeForTest
	VersionPrefixForTest                 = wirekit.VersionPrefixForTest
	WholeDurationUnitsForTest            = wirekit.WholeDurationUnitsForTest
)

func ListAnswerKeyEtagForTest(v *wirekit.ListAnswerKey) string {
	return wirekit.ListAnswerKeyEtagForTest(v)
}

func ListAnswerKeyOwnerForTest(v *wirekit.ListAnswerKey) *string {
	return wirekit.ListAnswerKeyOwnerForTest(v)
}

func ListAnswerKeyRouteForTest(v *wirekit.ListAnswerKey) string {
	return wirekit.ListAnswerKeyRouteForTest(v)
}

func NewListAnswerKeyForTest(f wirekit.ListAnswerKeyFieldsForTest) *wirekit.ListAnswerKey {
	return wirekit.NewListAnswerKeyForTest(f)
}

func NewPageForTest[T any](items []T, total int, query wirekit.PageQuery) wirekit.Page[T] {
	return wirekit.NewPageForTest[T](items, total, query)
}

func NewReceivingKeyForTest(f wirekit.ReceivingKeyFieldsForTest) *wirekit.ReceivingKey {
	return wirekit.NewReceivingKeyForTest(f)
}

func NewRequestKeyClaimForTest(f wirekit.RequestKeyClaimFieldsForTest) *wirekit.RequestKeyClaim {
	return wirekit.NewRequestKeyClaimForTest(f)
}

func NewResolvedCallerForTest(f wirekit.ResolvedCallerFieldsForTest) *wirekit.ResolvedCaller {
	return wirekit.NewResolvedCallerForTest(f)
}

func NewV2RequestForTest(f wirekit.V2RequestFieldsForTest) *wirekit.V2Request {
	return wirekit.NewV2RequestForTest(f)
}

func PageOfForTest[T any](items []T, query wirekit.PageQuery) wirekit.Page[T] {
	return wirekit.PageOfForTest[T](items, query)
}

func QuestionMapETagSealAeadsForTest(v *wirekit.QuestionMapETagSeal) []cipher.AEAD {
	return wirekit.QuestionMapETagSealAeadsForTest(v)
}

func RequestKeyClaimAttemptForTest(v *wirekit.RequestKeyClaim) int {
	return wirekit.RequestKeyClaimAttemptForTest(v)
}

func RequestKeyClaimCreatedAtForTest(v *wirekit.RequestKeyClaim) *time.Time {
	return wirekit.RequestKeyClaimCreatedAtForTest(v)
}

func RequestKeyClaimKeyForTest2(v *wirekit.RequestKeyClaim) string {
	return wirekit.RequestKeyClaimKeyForTest2(v)
}

func RequestKeyClaimLoginForTest(v *wirekit.RequestKeyClaim) string {
	return wirekit.RequestKeyClaimLoginForTest(v)
}

func ResolvedCallerActorForTest(v *wirekit.ResolvedCaller) *model.Actor {
	return wirekit.ResolvedCallerActorForTest(v)
}

func ResolvedCallerErrForTest(v *wirekit.ResolvedCaller) error {
	return wirekit.ResolvedCallerErrForTest(v)
}

func ResolvedCallerHumanForTest(v *wirekit.ResolvedCaller) bool {
	return wirekit.ResolvedCallerHumanForTest(v)
}

func TestHookV2Pattern(pattern string) string {
	return wirekit.TestHookV2Pattern(pattern)
}

func V2BodyForTest[T any](r *http.Request) T {
	return wirekit.V2BodyForTest[T](r)
}

func V2QueryForTest[T any](r *http.Request) T {
	return wirekit.V2QueryForTest[T](r)
}

func V2RequestBodyReadForTest(v *wirekit.V2Request) bool {
	return wirekit.V2RequestBodyReadForTest(v)
}

func V2RequestMembersForTest(v *wirekit.V2Request) map[string]json.RawMessage {
	return wirekit.V2RequestMembersForTest(v)
}

//go:build testhooks

package wirekit

import (
	"crypto/cipher"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DeclaresMemberForTest = routing.DeclaresMember

var IfNoneMatchMatchesForTest = IfNoneMatchMatches

const KeyedBookkeepingForTest = KeyedBookkeeping

func NewPageForTest[T any](items []T, total int, query PageQuery) Page[T] {
	return NewPage[T](items, total, query)
}

const QuestionMapETagPrefixForTest = QuestionMapETagPrefix

func QuestionMapETagSealAeadsForTest(v *QuestionMapETagSeal) []cipher.AEAD { return v.Aeads }

var QuestionMapETagSealOpenOpaqueForTest = QuestionMapETagSeal.OpenOpaque

var QuestionMapETagSealSealForTest = QuestionMapETagSeal.Seal

type QuestionMapTagStateForTest = QuestionMapTagState

type ReceivingBodiesForTest = ReceivingBodies

var ReceivingBodiesReceivedForTest = (*ReceivingBodies).Received

func RequestKeyClaimAttemptForTest(v *RequestKeyClaim) int { return v.Attempt }

func RequestKeyClaimKeyForTest2(v *RequestKeyClaim) string { return v.Key }

func RequestKeyClaimLoginForTest(v *RequestKeyClaim) string { return v.Login }

func ResolvedCallerErrForTest(v *ResolvedCaller) error { return v.Err }

func ResolvedCallerHumanForTest(v *ResolvedCaller) bool { return v.Human }

var ResolvesForTest = Resolves

type RunReportRecoveryForTest = RunReportRecovery

type ServerQuestionsStateFieldsForTest struct {
	QuestionMapSeal QuestionMapETagSeal
}

const StoredSuccessorValueForTest = StoredSuccessorValue

const SuccessorRelForTest = SuccessorRel

var V2AsOfForTest = V2AsOf

var WholeDurationUnitsForTest = WholeDurationUnits

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RequestKeyLoginForTest = RequestKeyLogin

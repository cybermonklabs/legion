//go:build testhooks

package wirekit

import (
	"encoding/json"
	"net/http"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DecodedV2ForTest = DecodedV2

var ErrJSONTooLargeForTest = ErrJSONTooLarge

var ErrTransactionPastBoundForTest = ErrTransactionPastBound

var LimitToTransactionBoundForTest = LimitToTransactionBound

var ListAnswerCacheKeepForTest = (*ListAnswerCache).Keep

const ListAnswerEntryBytesForTest = listAnswerEntryBytes

func ListAnswerKeyEtagForTest(v *ListAnswerKey) string { return v.Etag }

type ListAnswerKeyFieldsForTest struct {
	Etag  string
	Owner string
	Route string
}

func ListAnswerKeyOwnerForTest(v *ListAnswerKey) *string { return &v.Owner }

func ListAnswerKeyRouteForTest(v *ListAnswerKey) string { return v.Route }

var MissingRowV1ForTest = MissingRowV1

func NewListAnswerKeyForTest(f ListAnswerKeyFieldsForTest) *ListAnswerKey {
	return &ListAnswerKey{Etag: f.Etag, Owner: f.Owner, Route: f.Route}
}

var RefPrefixAmbiguousRefusalForTest = RefPrefixAmbiguousRefusal

var RequestSessionForTest = RequestSession

const ServerTransactionBoundForTest = ServerTransactionBound

type TransactionBoundKeyForTest = TransactionBoundKey

var V2BodyArmForTest = V2BodyArm

func V2BodyForTest[T any](r *http.Request) T { return V2Body[T](r) }

func V2RequestBodyReadForTest(v *V2Request) bool { return v.BodyRead }

func V2RequestMembersForTest(v *V2Request) map[string]json.RawMessage { return v.Members }

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

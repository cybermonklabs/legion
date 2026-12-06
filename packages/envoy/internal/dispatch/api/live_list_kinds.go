package api

import (
	"reflect"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// The list views beside the delivery views (INFRA-7334): the reader's own credential requests,
// as GET /api/v1/credential-requests answers them, and the Inbox, as GET /api/v1/inbox answers
// it. Each names its kind and nothing else, is answered in the delivery views' frames (a
// DeliveryLiveSnapshot, then DeliveryLiveDeltas), and is resumed with a DeliveryLiveResume.
const (
	credentialRequestsLiveView = "credential_requests"
	inboxLiveView              = "inbox"
)

// credentialRequestsLiveBody is a credential_requests view's body: the reader's own requests as
// GET /api/v1/credential-requests answers them, pending rows before expired ones, each newest
// first, then by record id; Total, the count of every row, those past the view's bound included;
// and Broker, what the broker answered: "answered", "unavailable" when its last read failed and
// Pending holds the rows of the read before, or "none" on a Dispatch with no broker, whose
// Pending is null.
type credentialRequestsLiveBody struct {
	Pending []wire.PendingEntry `json:"pending"`
	Total   int                 `json:"total"`
	Broker  string              `json:"broker"`
}

// inboxLiveBody is an inbox view's body: the Inbox's first rows, as listInbox answers them and in
// its order, up to the view's bound, and Total, the count of every row, those past the bound
// included.
type inboxLiveBody struct {
	Asks  []inboxAsk `json:"asks"`
	Total int        `json:"total"`
}

// listLiveKinds is each list view kind's classes: how a delta sends its body, which
// encodeDeliveryBody and diffDeliveryBody read, as they read a delivery kind's (deliveryLiveKinds).
// A credential request has no id of its own, so the pending list is keyed by its record_id; an
// Inbox row is keyed by its ask's id, the default. Each count is sent whole, and so is the
// broker's answer.
var listLiveKinds = map[string]deliveryLiveClasses{
	credentialRequestsLiveView: {
		body:  reflect.TypeFor[credentialRequestsLiveBody](),
		lists: []string{"pending"},
		ids:   map[string]string{"pending": "record_id"},
		whole: map[string][]string{"total": nil, "broker": nil},
	},
	inboxLiveView: {
		body:  reflect.TypeFor[inboxLiveBody](),
		lists: []string{"asks"},
		whole: map[string][]string{"total": nil},
	},
}

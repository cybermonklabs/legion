// Package broadcasts declares the reads of Dispatch's broadcasts: a broadcast is one message that a
// person sent to many sessions. Package conversations of internal/dispatch/api holds their handlers
// (BroadcastOperations).
package broadcasts

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("broadcasts", routing.Policy{
	Resource: "broadcasts",
	Key:      "{id}",
	Versions: routing.OnlyV2,
})

var noHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}

// Paging finds the pages of the broadcasts, newest first.
var Paging = resource.PagedBy(keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "b.created_at", Type: keyset.Time, Descending: true},
	{SQL: "b.id", Type: keyset.UUID, Descending: true},
}})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/broadcasts",
		Description: "The broadcasts, which need the person scope, newest first, each with recipients, how many sessions it " +
			"reached, and replies, how many of them answered. Both count only the recipients whose copy the caller may " +
			"read, and a broadcast with none is left out. limit 0 " +
			"to 200 (default 50); next is the address of the next page, and null on the last.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerPerson},
		Sight:    routing.SightOpenOnly,
		Kind:     routing.KindCollection,
		Read:     noHistory,
		List:     resource.Bounds,
		Orders:   Paging.Orders(),
		Refusals: slices.Concat(resource.ListRefusals, Paging.Refusals()),
	},
})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, ReadAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/broadcasts/{id}",
		Description: "One broadcast, which needs the person scope, with every recipient whose copy the caller may read: the copy " +
			"it was sent with its delivery attempts, and the replies threaded under it, recipients in the order the send " +
			"named them (a broadcast from before that order was stored falls back to created_at, id). 404 " +
			"BROADCAST_NOT_FOUND for an id no broadcast has, and for a broadcast with no such recipient.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight:  routing.SightOpenOnly,
		Kind:   routing.KindItem,
		Read:   noHistory,
		IDs:    &routing.IDRoute{Reason: "a broadcast id: one send to many sessions"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.BroadcastMissing, Code: apicode.BroadcastNotFound},
		},
	},
})

type ListInput struct {
	routing.Chain
	resource.TokenPage
}

type ListAnswer struct {
	Body dispatchwire.List[BroadcastSummary]
}

type ReadInput struct {
	routing.Chain
	ID string `path:"id"`
}

type ReadAnswer struct{ Body BroadcastRead }

type Broadcast struct {
	ID        string                   `json:"id"`
	Author    model.Actor              `json:"author"`
	Body      string                   `json:"body"`
	BodyTree  displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Delivery  string                   `json:"delivery"`
	CreatedAt time.Time                `json:"created_at"`
}

type BroadcastSummary struct {
	Broadcast  `dispatch:"private"`
	Recipients int `json:"recipients"`
	Replies    int `json:"replies"`
}

type BroadcastRecipient struct {
	SessionID string                       `json:"session_id"`
	Message   displaymodel.ShapedMessage   `json:"message"`
	Replies   []displaymodel.ShapedMessage `json:"replies"`
}

type BroadcastRead struct {
	Broadcast  `dispatch:"private"`
	Recipients []BroadcastRecipient `json:"recipients"`
}

// Package handoffs declares Dispatch's handoffs: what one phase of an issue's work leaves for the next.
package handoffs

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("handoffs", routing.Policy{})

// Newest is the paging of an issue's handoffs.
var Newest = resource.PagedBy(keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "created_at", Type: keyset.Time, Descending: true},
	{SQL: "id", Type: keyset.UUID, Descending: true},
}})

// List is the handoffs of one issue.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/handoffs",
		Description: fmt.Sprintf("The handoffs of one issue, a closed one too, newest first. "+
			"The latest handoff of a phase is the one with the highest version, which its time need not show. ids names at most %d handoffs. "+
			"The texts and the trees of one answer stop at %d bytes as sent: a handoff whose text and trees would pass that, and each one after it, "+
			"is listed with no body and named in left. The first text is always there, whatever its size.",
			contracts.HandoffBodiesMaxIDs, contracts.HandoffBodiesMaxBytes),
	},
	Policy: routing.Policy{
		Versions:      routing.OnlyV2,
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightFiltered,
		CrossProject:  true,
		Resource:      "handoffs",
		Kind:          routing.KindCollection,
		Key:           "{id}",
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:          resource.Bounds,
		Orders:        Newest.Orders(),
		OnRequestPool: true,
		Refusals: slices.Concat(resource.ListRefusals, Newest.Refusals(), []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
		}),
	},
})

// ListInput is what a request for the list names.
type ListInput struct {
	routing.Chain
	resource.TokenPage
	Issue   string   `query:"issue" required:"true" doc:"The issue whose handoffs are listed."`
	Phase   string   `query:"phase" doc:"Keeps the handoffs of one phase, a lowercase slug."`
	IDs     []string `query:"ids" doc:"Keeps the handoffs with these ids, whole uuids separated by commas. An id that is no handoff of the issue is left out. With include=body the texts are counted in this order."`
	Include []string `query:"include" enum:"body" doc:"body adds the text of each handoff as it was sent, and with Dispatch-Trees: 1 its field_trees. A page then holds at most 20 handoffs, also without limit."`
	Trees   string   `header:"Dispatch-Trees" doc:"1 asks for the trees that a reader is shown of the texts."`
}

// ListOutput is the answer to it.
type ListOutput struct{ Body HandoffList }

// HandoffV2 is one handoff of the list.
type HandoffV2 struct {
	model.HandoffSummary
	Body       *string                             `json:"body,omitempty"`
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

// HandoffList is one page of the list.
type HandoffList struct {
	dispatchwire.List[HandoffV2] `dispatch:"private"`

	Left []string `json:"left,omitempty" doc:"With include=body, the handoffs of this page whose texts did not fit into the answer."`
}

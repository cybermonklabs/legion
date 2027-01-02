// Package unsubscriberequests declares the list of the open unsubscribe requests of an agent: what the
// agent's own program still has to unsubscribe from.
package unsubscriberequests

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Operations is the module's set.
var Operations = routing.NewSet("unsubscribe-requests", routing.Policy{})

// Paging finds the pages of the list. Go sorts the rows, so the columns have no SQL.
var Paging = resource.PagedBy(keyset.Order{
	Name: "requested_at", Fixed: true,
	Columns: []keyset.Column{{Type: keyset.Time}, {Type: keyset.Integer}},
})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/agents/{session_id}/unsubscribe-requests",
		Description: "The open unsubscribe requests of the agent, the oldest first. A request is open until the agent's own " +
			"program reports it. Read every page before the first report.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.AgentPlugin}},
		Resource: "unsubscribe-requests", Kind: routing.KindCollection, Key: "{event_id}", TimeFields: []string{"requested_at"},
		Caller: routing.Caller{Kind: routing.CallerNamedSession, Refusal: apicode.ActorSessionMismatch},
		Sight:  routing.SightOwn, OnRequestPool: true,
		OwnerRules: []ownerrule.Rule{store.OwnerFindsUnsubscribeRequests},
		Read:       routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:       resource.Bounds, Orders: Paging.Orders(),
		NoCommand: "program-only:unsubscribe-requests",
		Refusals: slices.Concat(resource.ListRefusals, Paging.Refusals(), []apicode.Refusal{
			{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch},
		}),
	},
})

type ListInput struct {
	routing.Chain
	resource.TokenPage
	SessionID string `path:"session_id"`
}

type ListAnswer struct {
	Body dispatchwire.List[UnsubscribeRequest]
}

// UnsubscribeRequest is a request to an agent to end its subscription to some topics, which its own
// program has not reported as done.
type UnsubscribeRequest struct {
	EventID     string    `json:"event_id" doc:"The id that the request's message has on Envoy. The report of the request names it."`
	Topics      []string  `json:"topics" nullable:"false" doc:"The topics whose subscription the program ends."`
	RequestedAt time.Time `json:"requested_at"`
}

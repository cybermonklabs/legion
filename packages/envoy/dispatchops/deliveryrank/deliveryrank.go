// Package deliveryrank declares the read of the delivery rank of a project's issues. Package issues of
// internal/dispatch/api holds the handler (DeliveryRankOperations), and package deliveryrank of
// internal/dispatch the order.
package deliveryrank

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("deliveryrank", routing.Policy{Versions: routing.OnlyV2})

// Description says what a call of the delivery rank of a project does, at each version.
var Description = fmt.Sprintf("Read the delivery rank of up to %d entries across returned, starting and holding from one snapshot. The returned and starting arrays are required; holding and waiting default to empty arrays. A key must be valid and may appear only once in the line and once in holding. waiting names the keys of returned and starting that wait for a slot, each once; it is not counted in the bound, because it names only keys of the line. rank_order is always board_rank_alone, and a line that holds a key is one band, all: its returned keys in their request order, then its starting keys in rank order. "+issues.DeliveryRankRule+" first is the first waiting key in that line, or null when waiting is empty. For each holder, below_first says whether first ranks above it. The read takes inputs only from projects that the caller may see, by Dispatch's project access rule. An issue of any other project lends no rank and is absent from read_set. hidden_inputs is always false. An unreadable project answers as a project that does not exist does. If a bound stops the read or a requested issue is missing from the project, answer unread instead of a partial decision. A project-scoped credential may request only its own project. Writes no row and appends no event.", issues.DeliveryRankMaxIssues)

// OfProject reads the delivery rank of the issues that the body names.
var OfProject = routing.Declare(Operations, routing.Operation[Input, Answer]{
	Huma: huma.Operation{
		Method:      http.MethodPost,
		Path:        "/projects/{key}/delivery-rank",
		Description: Description,
	},
	Policy: routing.Policy{
		Resource: "delivery-rank", Kind: routing.KindComputation,
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightPath,
		Scope:  routing.ScopeProject, ProjectOf: routing.ProjectPathProject, OwnProjectOnly: true,
		DelegationRead: true,
		NoRequestKey:   true,
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.DeliveryRankBodyInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: issues.DeliveryRankUnread{}}}},
})

type Input struct {
	routing.Chain
	Key  string `path:"key"`
	Body issues.DeliveryRankRequest
}

// Answer is an issues.DeliveryRankDecision, or an issues.DeliveryRankUnread where Dispatch could not read
// the order.
type Answer struct {
	routing.JSONOf[issues.DeliveryRankDecision]
	Body any
}

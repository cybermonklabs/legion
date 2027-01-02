package handoffs

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ReadOne is one handoff with its text.
var ReadOne = routing.Declare(Operations, routing.Operation[ReadOneInput, ReadOneOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/handoffs/{id}",
		Description: "One handoff by id with its body, the text as stored, check_states_serial only where a " +
			"handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, " +
			"and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming " +
			"the step's session); " +
			"a closed issue's too. A caller that sent Dispatch-Trees: 1 is also given field_trees: " +
			"the tree a reader is shown of each string the body's card draws, keyed by that string's JSON Pointer into " +
			"the body (/summary, /proof/0), as GET /api/v1/handoffs/{id} gives it. 404 HANDOFF_NOT_FOUND for an id no " +
			"handoff has, and for a handoff of an issue the caller cannot see.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Resource: "handoffs",
		Kind:     routing.KindItem,
		Key:      "{id}",
		IDs:      &routing.IDRoute{Reason: "a handoff id: one phase's record on an issue"},
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.HandoffMissing, Code: apicode.HandoffNotFound},
		},
	},
})

// ReadOneInput is what a request for one handoff names.
type ReadOneInput struct {
	routing.Chain
	ID    string `path:"id"`
	Trees string `header:"Dispatch-Trees" doc:"1 asks for the trees that a reader is shown of the text."`
}

// ReadOneOutput is the answer to it.
type ReadOneOutput struct{ Body Handoff }

// Handoff is one handoff with its text as it was sent.
type Handoff struct {
	model.Handoff
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

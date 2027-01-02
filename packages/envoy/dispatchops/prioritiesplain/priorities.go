// Package prioritiesplain declares the priorities' operations on Huma with no helper, for a count of lines.
package prioritiesplain

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set, with the policy that its four operations share.
var Operations = routing.NewSet("priorities", routing.Policy{
	Versions: routing.OnlyV2,
	Resource: "priorities",
	Key:      "{id}",
	Caller:   routing.Caller{Kind: routing.CallerSignedIn},
	Sight:    routing.SightOpenOnly,
})

var List = routing.DeclarePlain(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/priorities",
		Description: "The live priorities in rank order, each beside the work that advances it, and the two faults of that work. limit=0 answers no priority and, without include, the faults' counts alone.",
	},
	Policy: routing.Policy{
		Kind:         routing.KindCollection,
		CrossProject: true,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:         routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Refusals:     []apicode.Refusal{undeclaredKey, badLimit, badOffset},
	},
})

var Create = routing.DeclarePlain(Operations, routing.Operation[CreateInput, Answer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/priorities",
		DefaultStatus: http.StatusCreated,
		Description:   "Write one priority, at the last place of the order.",
	},
	Policy: routing.Policy{
		Kind:     routing.KindCollection,
		Scope:    routing.ScopeDeployment,
		Refusals: []apicode.Refusal{undeclaredKey, inputInvalid, idHeld},
	},
})

var Change = routing.DeclarePlain(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method:      http.MethodPatch,
		Path:        "/priorities/{id}",
		Description: "Write each of title, description, owner and rank that the body names, at least one, and leave the others alone.",
	},
	Policy: routing.Policy{
		Kind:     routing.KindItem,
		Scope:    routing.ScopeDeployment,
		IDs:      &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		Refusals: []apicode.Refusal{undeclaredKey, missing, inputInvalid, rankInvalid, changedSinceRead},
	},
})

var Delete = routing.DeclarePlain(Operations, routing.Operation[DeleteInput, struct{}]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/priorities/{id}",
		DefaultStatus: http.StatusNoContent,
		Description:   "Delete a priority. Its state becomes gone and its acts stay, so they still name who ended it and when.",
	},
	Policy: routing.Policy{
		Kind:     routing.KindItem,
		Scope:    routing.ScopeDeployment,
		IDs:      &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		Refusals: []apicode.Refusal{undeclaredKey, missing},
	},
})

var (
	undeclaredKey    = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	badLimit         = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	badOffset        = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
	missing          = apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}
	inputInvalid     = apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	idHeld           = apicode.Refusal{Condition: apicode.PriorityIDHeld, Code: apicode.PriorityExists}
	rankInvalid      = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	changedSinceRead = apicode.Refusal{Condition: apicode.PriorityWrittenSinceRead, Code: apicode.PriorityChanged}
)

type ListInput struct {
	routing.Chain
	Limit   int      `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds."`
	Offset  int      `query:"offset" minimum:"0" default:"0" doc:"How many things stand before the page."`
	Project []string `query:"project,explode" doc:"Counts the work and the faults of these projects alone. It leaves out no priority."`
	Include []string `query:"include" enum:"fault_issues" doc:"fault_issues adds to each fault its issues."`
}

type CreateInput struct {
	routing.Chain
	Body priorities.CreatePriorityInput
}

type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body priorities.PatchPriorityInput
}

type DeleteInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *ActorInput
}

type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}

type ListAnswer struct{ Body priorities.PrioritiesV2 }

type Answer struct{ Body displaymodel.Priority }

// Package priorities declares Dispatch's priorities: the aims, in one order, that say which work
// comes first. A priority belongs to no project. Package issues of internal/dispatch/api holds the
// handlers (PriorityOperations), and package prioritystore the statements.
package priorities

import (
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("priorities", routing.Policy{})

// Missing is the refusal where no live priority has the id of the address.
var Missing = apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}

var priority = resource.Kind{
	Policy: routing.Policy{
		Resource:     "priorities",
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Sight:        routing.SightOpenOnly,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Scope:        routing.ScopeDeployment,
		CrossProject: true,
		KeptAnswer:   routing.KeptNoProject,
		IDs:          &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
	},
	Missing: Missing,
}

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/priorities",
		Description: "The live priorities in rank order, each beside the work that advances it, and the two faults of that work. limit=0 answers no priority and, without include, the faults' counts alone.",
	},
	Policy: priority.List(resource.DecodedOffsetRefusals...),
})

var Create = routing.Declare(Operations, routing.Operation[CreateInput, Answer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/priorities",
		DefaultStatus: http.StatusCreated,
		Description:   "Write one priority, at the last place of the order. 400 PRIORITY_INPUT is a title with nothing in it or over its bound, and an id that is no slug, is over its bound, or is none or any. A credential held to one project is refused, since a priority belongs to none.",
	},
	Policy: priority.Create(inputInvalid, idHeld),
})

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method:      http.MethodPatch,
		Path:        "/priorities/{id}",
		Description: "Write each of title, description, owner and rank that the body names, and leave the others alone. 400 PRIORITY_INPUT is a body that names nothing to write, a title with nothing in it or over its bound, and in expected a value of what the body does not write, a list of no values, and anything that is neither a text nor a list of texts. 400 RANK_INPUT is a rank that names no neighbour, this priority itself or one that is not live, and two neighbours that do not stand in that order. A credential held to one project is refused.",
	},
	Policy: priority.WriteOne(inputInvalid, rankInvalid, changedSinceRead),
})

var Delete = routing.Declare(Operations, routing.Operation[DeleteInput, struct{}]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/priorities/{id}",
		DefaultStatus: http.StatusNoContent,
		Description:   "Delete a priority. Its state becomes gone and its acts stay, so they still name who ended it and when. One that is gone already is 404 PRIORITY_NOT_FOUND. A credential held to one project is refused.",
	},
	Policy: priority.WriteOne(),
})

var ListActs = routing.Declare(Operations, routing.Operation[ListActsInput, ListActsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/priorities/{id}/acts",
		Description: "One priority's own acts. " +
			"field is what was stated - title, description, owner and rank, state (live when " +
			"it was made, gone when it was deleted) and visibility; advances is the relation an issue states on it. " +
			"value is what an attribute write wrote and is empty on an advances act; issue is the issue at the other end " +
			"of an advances act and is empty on an attribute write; asserted is false on the act that retracted an " +
			"advances and true on the others. sort=-at, the default, lists the newest first, and sort=at the oldest. A " +
			"deleted priority still answers its acts, the delete its newest. limit 1 to 200 (default 50) and offset. " +
			"404 PRIORITY_NOT_FOUND for an id no priority carries.",
	},
	Policy: routing.Policy{
		Resource: "acts",
		Kind:     routing.KindCollection,
		Versions: routing.OnlyV2,
		Caller:   priority.Policy.Caller,
		Sight:    priority.Policy.Sight,
		Read:     priority.Policy.Read,
		IDs:      priority.Policy.IDs,
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			Missing,
		},
	},
})

var (
	inputInvalid     = apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	idHeld           = apicode.Refusal{Condition: apicode.PriorityIDHeld, Code: apicode.PriorityExists}
	rankInvalid      = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	changedSinceRead = apicode.Refusal{Condition: apicode.PriorityWrittenSinceRead, Code: apicode.PriorityChanged}
)

type ListInput struct {
	routing.Chain
	resource.OffsetPage
	Project []string `query:"project,explode" doc:"Counts the work and the faults of these projects alone. It leaves out no priority."`
	Include []string `query:"include" enum:"fault_issues" doc:"fault_issues adds to each fault its issues."`
}

type CreateInput struct {
	routing.Chain
	Body CreatePriorityInput
}

type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body PatchPriorityInput
}

type DeleteInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *resource.ActorInput
}

type ListActsInput struct {
	routing.Chain
	ID     string `path:"id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int    `query:"offset" minimum:"0" default:"0"`
	Sort   string `query:"sort" enum:"at,-at" default:"-at"`
}

type ListAnswer struct{ Body PrioritiesV2 }

type ListActsAnswer struct {
	Body dispatchwire.Page[displaymodel.PriorityAct]
}

type Answer struct{ Body displaymodel.Priority }

type PrioritiesV2 struct {
	dispatchwire.Page[displaymodel.PriorityRow] `dispatch:"private"`

	WorkUnderNoPriority WorkUnderNoPriorityV2 `json:"work_under_no_priority" doc:"The open issues in flight (in_progress, testing, needs_review, retro) that advance no live priority."`
	PriorityWorkParked  PriorityWorkParkedV2  `json:"priority_work_parked" doc:"The open issues in backlog or icebox that state a live priority of their own, one that no issue above them has."`
	Empty               string                `json:"empty,omitempty" doc:"Why the list is empty, where no priority is live."`
}

type WorkUnderNoPriorityV2 struct {
	Count     int                    `json:"count"`
	ByProject *map[string]int        `json:"by_project,omitempty"`
	Issues    *[]model.PriorityIssue `json:"issues,omitempty" doc:"The newest 50."`
}

type PriorityWorkParkedV2 struct {
	Count      int                    `json:"count"`
	ByPriority *map[string]int        `json:"by_priority,omitempty" doc:"An issue that states two priorities counts under each."`
	Issues     *[]model.PriorityIssue `json:"issues,omitempty" doc:"The newest 50."`
}

// CreatePriorityInput is what a create writes. The title's bounds are those of the title without the space
// around it. Huma would count that space, and refuse a title that is taken today, so the decoder goes on
// reading this address and that of the edit (app.Module's Served).
type CreatePriorityInput struct {
	ID          string       `json:"id" maxLength:"200" doc:"A slug, which is words of a to z and 0 to 9 with a hyphen between them, but not none or any. Without one, the title written as a slug, cut at the end of a word; a title that gives no slug takes priority- and the first 12 hex digits of its SHA-256."`
	Title       string       `json:"title" required:"true" minLength:"1" maxLength:"1000" doc:"Counted in UTF-16 units, as an issue's title is, without the space around it."`
	Description string       `json:"description" doc:"Markdown of any length."`
	Owner       string       `json:"owner"`
	Actor       *model.Actor `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

type PatchPriorityInput struct {
	Title       *string                `json:"title" minLength:"1" maxLength:"1000" doc:"Counted in UTF-16 units, as an issue's title is, without the space around it."`
	Description *string                `json:"description" doc:"Markdown of any length."`
	Owner       *string                `json:"owner"`
	Rank        *wire.RankInput        `json:"rank" doc:"The new place in the order, by one live neighbour or both."`
	Expected    *PatchPriorityExpected `json:"expected" doc:"What the edit started from. The write goes ahead only where the priority still holds it, and is 409 PRIORITY_CHANGED, with the values of now, where it does not. Each value is compared with the stored one exactly, and a title is stored without the space around it, so send the title as you read it. The compare and the write are one step, so no other write comes between them. Without it, the write goes over whatever is stored."`
	Actor       *model.Actor           `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

type PatchPriorityExpected struct {
	Title       *ExpectedText `json:"title"`
	Description *ExpectedText `json:"description"`
}

// ExpectedText is the text that an edit started from, or a list of the texts that the write may go over,
// as the request sent it.
type ExpectedText json.RawMessage

func (text ExpectedText) MarshalJSON() ([]byte, error) { return json.RawMessage(text).MarshalJSON() }

func (text *ExpectedText) UnmarshalJSON(sent []byte) error {
	return (*json.RawMessage)(text).UnmarshalJSON(sent)
}

func (ExpectedText) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{
		"anyOf": [{"type": "string"}, {"type": "array", "items": {"type": "string"}, "minItems": 1}],
		"description": "the value the edit began from, or a list of the values the write may go over"
	}`), nil
}

func (ExpectedText) InlineJSONSchema() {}

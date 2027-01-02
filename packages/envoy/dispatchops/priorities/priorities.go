// Package priorities declares Dispatch's priorities: the aims, in one order, that say which work
// comes first. A priority belongs to no project.
package priorities

import (
	"encoding/json"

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

var priority = resource.Kind[displaymodel.Priority]{
	Path: "/priorities",
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightOpenOnly,
		Scope:  routing.ScopeDeployment,
	},
	ID:      "a priority id, a slug of its own and no uuid at all",
	Missing: apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound},
}

var (
	List = resource.List[PrioritiesInput, PrioritiesQuery, PrioritiesV2](Operations, priority,
		"The live priorities in rank order, each beside the work that advances it, and the two faults of that work. "+
			"limit=0 answers no priority and, without include, the faults' counts alone.")

	Create = resource.Create[CreatePriorityInput](Operations, priority,
		"Write one priority, at the last place of the order.",
		inputInvalid, idHeld)

	Change = resource.Change[PatchPriorityInput](Operations, priority,
		"Write each of title, description, owner and rank that the body names, at least one, and leave the others alone.",
		inputInvalid, rankInvalid, changedSinceRead)

	Delete = resource.Delete(Operations, priority,
		"Delete a priority. Its state becomes gone and its acts stay, so they still name who ended it and when.")
)

var (
	inputInvalid     = apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	idHeld           = apicode.Refusal{Condition: apicode.PriorityIDHeld, Code: apicode.PriorityExists}
	rankInvalid      = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	changedSinceRead = apicode.Refusal{Condition: apicode.PriorityWrittenSinceRead, Code: apicode.PriorityChanged}
)

type PrioritiesInput struct {
	routing.Chain
	PrioritiesQuery
}

type PrioritiesQuery struct {
	routing.PageQuery `dispatch:"private"`
	Project           []string `query:"project" description:"Counts the work and the faults of these projects alone. It leaves out no priority."`
	Include           []string `query:"include,comma" enum:"fault_issues" description:"fault_issues adds to each fault its issues."`
}

type PrioritiesV2 struct {
	dispatchwire.Page[displaymodel.PriorityRow] `dispatch:"private"`

	WorkUnderNoPriority WorkUnderNoPriorityV2 `json:"work_under_no_priority" description:"The open issues in flight (in_progress, testing, needs_review, retro) that advance no live priority."`
	PriorityWorkParked  PriorityWorkParkedV2  `json:"priority_work_parked" description:"The open issues in backlog or icebox that state a live priority of their own, one that no issue above them has."`
	Empty               string                `json:"empty,omitempty" description:"Why the list is empty, where no priority is live."`
}

type WorkUnderNoPriorityV2 struct {
	Count     int                    `json:"count"`
	ByProject *map[string]int        `json:"by_project,omitempty"`
	Issues    *[]model.PriorityIssue `json:"issues,omitempty" description:"The newest 50."`
}

type PriorityWorkParkedV2 struct {
	Count      int                    `json:"count"`
	ByPriority *map[string]int        `json:"by_priority,omitempty" description:"An issue that states two priorities counts under each."`
	Issues     *[]model.PriorityIssue `json:"issues,omitempty" description:"The newest 50."`
}

type CreatePriorityInput struct {
	ID          string       `json:"id" maxLength:"200" pattern:"^([a-z0-9]+(-[a-z0-9]+)*)?$" description:"Any slug but none and any. Without one, the title written as a slug, cut at the end of a word; a title that gives no slug takes priority- and the first 12 hex digits of its SHA-256."`
	Title       string       `json:"title" required:"true" minLength:"1" maxLength:"1000" description:"Counted in UTF-16 units, as an issue's title is, without the space around it."`
	Description string       `json:"description" description:"Markdown of any length."`
	Owner       string       `json:"owner"`
	Actor       *model.Actor `json:"actor" description:"The session that writes, for a caller with a bearer token."`
}

type PatchPriorityInput struct {
	Title       *string                `json:"title" minLength:"1" maxLength:"1000" description:"Counted in UTF-16 units, as an issue's title is, without the space around it."`
	Description *string                `json:"description" description:"Markdown of any length."`
	Owner       *string                `json:"owner"`
	Rank        *wire.RankInput        `json:"rank" description:"The new place in the order, by one live neighbour or both."`
	Expected    *PatchPriorityExpected `json:"expected" description:"What the edit started from. The write goes ahead only where the priority still holds it, and is 409 PRIORITY_CHANGED, with the values of now, where it does not. The compare and the write are one step, so no other write comes between them. Without it, the write goes over whatever is stored."`
	Actor       *model.Actor           `json:"actor" description:"The session that writes, for a caller with a bearer token."`
}

type PatchPriorityExpected struct {
	Title       json.RawMessage `json:"title" description:"A string, or a list of the strings that the write may go over. Only beside a title."`
	Description json.RawMessage `json:"description" description:"As title. Only beside a description."`
}

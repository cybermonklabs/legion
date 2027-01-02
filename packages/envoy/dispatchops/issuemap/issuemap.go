// Package issuemap declares the map of one issue's tree, which Dispatch's page draws. Package issues of
// internal/dispatch/api holds the handler (IssueMapOperations).
package issuemap

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("issuemap", routing.Policy{})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, Answer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/issues/{key}/map",
		Description: Description,
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.WebPage}},
		Resource: "map", Kind: routing.KindSingleton,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: Refusals(),
	},
	Answers: routing.AnswerForm{Refusals: RefusalBodies()},
})

// Description is the text of the read, which the public address of the map states too.
const Description = "Read the map of one issue tree in one request: drawn cards in lanes, their arrows, and the outside issues the cards wait on. " +
	"The cards are the issue's children and grandchildren, at most 200; more answer too_many.cards and empty lanes, arrows and outside lists. " +
	"Each drawn issue carries its status, claim, own and resolved priority, the resolved priority's source issue " +
	"(priority_from), subtree done/total counts and newest change. Blocked-by links and the stored qualified needs of " +
	"the selected plans, from the whole subtree, give the arrows and outside issues. An arrow of plan needs states " +
	"kind plan_needs, and an outside issue names the cards whose plan needs wait on it in plan_needed_by. " +
	"Within a lane, cards in loops of lifted arrows share a column and name their group. " +
	"The read walks at most 10,000 descendants to find their links; more answer 422 MAP_TOO_LARGE with found, the count read before stopping, and limit, the bound. " +
	"The walk reads one descendant past that bound and stops there. " +
	"A missing issue is 404 ISSUE_NOT_FOUND."

// Refusals are those of the read at each of its addresses.
func Refusals() []apicode.Refusal {
	return []apicode.Refusal{
		{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
		{Condition: apicode.MapWalkTooLarge, Code: apicode.MapTooLarge},
	}
}

// RefusalBodies are the refusals of the read whose bodies hold more than a code and a message.
func RefusalBodies() []routing.StatusBody {
	return []routing.StatusBody{{Status: http.StatusUnprocessableEntity, Body: IssueMapTooLarge{}}}
}

type ReadInput struct {
	Key string `path:"key"`
}

type Answer struct{ Body IssueMapResponse }

type IssueMapResponse struct {
	Lanes   []IssueMapLane    `json:"lanes"`
	Arrows  []IssueMapArrow   `json:"arrows"`
	Outside []IssueMapOutside `json:"outside"`
	TooMany *IssueMapTooMany  `json:"too_many,omitempty"`
}

type IssueMapLane struct {
	Head  *IssueMapHead  `json:"head"`
	Cards []IssueMapCard `json:"cards"`
}

type IssueMapHead struct {
	Key              string            `json:"key"`
	Title            string            `json:"title"`
	Status           string            `json:"status" closedset:"issue_status"`
	Priority         *int              `json:"priority"`
	ResolvedPriority *int              `json:"resolved_priority"`
	PriorityFrom     *string           `json:"priority_from"`
	SubtreeDone      int               `json:"subtree_done"`
	SubtreeTotal     int               `json:"subtree_total"`
	ActiveAt         time.Time         `json:"active_at"`
	Claim            *model.IssueClaim `json:"claim,omitempty"`
}

type IssueMapCard struct {
	IssueMapHead `dispatch:"private"`

	Column int      `json:"column"`
	Group  []string `json:"group,omitempty"`
}

type IssueMapArrow struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Links int    `json:"links"`
	Kind  string `json:"kind,omitempty"`
}

type IssueMapOutside struct {
	Key          string   `json:"key"`
	Title        string   `json:"title"`
	Status       string   `json:"status" closedset:"issue_status"`
	WaitedOnBy   []string `json:"waited_on_by"`
	PlanNeededBy []string `json:"plan_needed_by,omitempty"`
}

type IssueMapTooMany struct {
	Cards int `json:"cards"`
}

type IssueMapTooLarge struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	Found int    `json:"found"`
	Limit int    `json:"limit"`
}

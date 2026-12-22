package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-priorities holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-priorities",
	"DELETE /api/v2/priorities/{id}",
	"GET /api/v2/priorities",
	"GET /api/v2/priorities/{id}/acts",
	"PATCH /api/v2/priorities/{id}",
	"POST /api/v2/priorities",
)

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/priorities":           {from: "GET /api/v1/priorities"},
	"GET /api/v2/priorities/{id}/acts": {from: "GET /api/v1/priorities/{id}/history", target: "/api/v2/priorities/$priority/acts"},
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/priorities": {
		{Name: "a blank title", Change: refusalBody("title", "  "), Code: apicode.PriorityInput},
	},
	"PATCH /api/v2/priorities/{id}": {
		{Name: "an expected title the priority no longer stores", Change: refusalBody("expected", map[string]any{"title": "A title the tour never wrote"}), Code: apicode.PriorityChanged},
		{Name: "an expected description beside no description written", Change: refusalBody("expected", map[string]any{"description": "A description the tour never wrote"}), Code: apicode.PriorityInput},
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v2/priorities", class: noVersion, handler: "(*server).listPrioritiesV2"},
	{route: "GET /api/v2/priorities/{id}/acts", class: noVersion, handler: "(*server).listPriorityActsV2"},
})

var _ = AddTourSteps("projects-priorities", projectsPrioritiesTourSteps)

// projectsPrioritiesTourSteps are the route tour's steps of the priority routes: each route, and
// the priorities' counts alone at limit 0.
func projectsPrioritiesTourSteps() []tourStep {
	alice := tourPerson("alice")
	priorityMissing := []tourMissing{{Param: "id", Value: "no-such-priority", Code: apicode.PriorityNotFound}}
	onPriority := func(body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.priority(t)}, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/priorities", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.priority(t)
				return tourRequest{Query: url.Values{"include": {"fault_issues"}, "project": {tour.project(t)}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/priorities", Name: "the counts alone", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"limit": {"0"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/priorities", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"title": fmt.Sprintf("A priority the tour writes %d", tour.keys.Add(1))}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/priorities/{id}", Status: http.StatusNoContent,
			Setup: onPriority(nil), Missing: priorityMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/priorities/{id}", Status: http.StatusOK,
			Setup:   onPriority(map[string]any{"title": "The tour renamed this priority", "owner": "alice"}),
			Missing: priorityMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/priorities/{id}/acts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.priority(t)}, Query: url.Values{"sort": {"at"}}, As: alice}
			},
			Missing: priorityMissing,
		},
	}
}

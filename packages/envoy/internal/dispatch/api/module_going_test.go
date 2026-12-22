package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-going holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-going",
	"GET /api/v2/going-actions",
	"GET /api/v2/going-requests/{id}/stream",
	"GET /api/v2/going-runs/{id}",
	"GET /api/v2/going-runs/{id}/events",
	"GET /api/v2/settings/text-model",
	"POST /api/v2/going-requests",
	"POST /api/v2/going-runs",
	"PUT /api/v2/going-runs/{id}/state",
)

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/going-actions":       {from: "GET " + goingCataloguePath, target: "/api/v2/going-actions"},
	"GET /api/v2/settings/text-model": {from: "GET /api/v1/going/capability", target: "/api/v2/settings/text-model"},
})

var _ = AddGetWriteDriveCopies(map[string]driveCopy{
	"GET /api/v2/going-requests/{id}/stream": {from: "GET /api/v1/going/requests/{id}/stream", target: "/api/v2/going-requests/$going/stream"},
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/going-requests/{id}/stream": "a going request's answer run",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/going-requests": {
		{Name: "a token that names another project, asking of a private project it does not name", Change: refusalGoingInAPrivateProject, Code: apicode.ProjectNotFound},
	},
})

var _ = AddTourSteps("misc-going", miscGoingTourSteps)

// miscGoingTourSteps are the route tour's steps of the going routes: each route, and a page of
// the going actions beside the whole catalogue.
func miscGoingTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/going-actions", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/going-actions", Name: "a page of it", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"2"}, "offset": {"1"}}),
		},
		{
			Method: http.MethodPost, Pattern: "/going-requests", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"words": "Which way does the tour go?"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/going-runs", Status: http.StatusCreated,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]string{"words": "Which way does the tour go?"}, As: tourBearer(tour.personToken)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: tourBearer(tour.personToken)}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := tourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: tourBearer(tour.personToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.send(t, tour.requireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"id": tour.goingRun(t)},
					Body: map[string]string{"state": "stopped"},
					As:   tourBearer(tour.personToken),
				}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
	}
}

var _ = AddTourSteps("projects-going", projectsGoingTourSteps)

// projectsGoingTourSteps is the route tour's step of the text model's settings.
func projectsGoingTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/settings/text-model", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
	}
}

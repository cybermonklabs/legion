package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = moduleRoutes("dispatch-going",
	"GET /api/v2/going-actions",
	"GET /api/v2/going-requests/{id}/stream",
	"GET /api/v2/going-runs/{id}",
	"GET /api/v2/going-runs/{id}/events",
	"GET /api/v2/going-runs/{id}/plan",
	"GET /api/v2/settings/text-model",
	"POST /api/v2/going-requests",
	"POST /api/v2/going-runs",
	"PUT /api/v2/going-runs/{id}/state",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v2/going-runs/{id}":        {target: "/api/v2/going-runs/$goingRun", statement: statementOf(`\bfrom\s+going_runs\s+r\s+where\b`)},
	"GET /api/v2/going-runs/{id}/events": {target: "/api/v2/going-runs/$goingRun/events", statement: statementOf(`\bfrom\s+going_run_events\b`)},
	"GET /api/v2/going-runs/{id}/plan": {
		target:    "/api/v2/going-runs/$goingRun/plan",
		statement: statementOf(`\bfrom\s+going_plans\s+p\b`),
		status:    http.StatusNotFound,
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/going-actions":       {from: "GET " + goingCataloguePath, target: "/api/v2/going-actions"},
	"GET /api/v2/settings/text-model": {from: "GET /api/v1/going/capability", target: "/api/v2/settings/text-model"},
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/going-requests/{id}/stream": "a going request's answer run",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/going-requests": {
		{Name: "a token that names another project, asking of a private project it does not name", Change: refusalGoingInAPrivateProject, Code: apicode.ProjectNotFound},
	},
})

var _ = AddGetWriteDriveCopies(map[string]driveCopy{
	"GET /api/v2/going-requests/{id}/stream": {from: "GET /api/v1/going/requests/{id}/stream", target: "/api/v2/going-requests/$going/stream"},
})

var _ = AddTourSteps("misc-going", miscGoingTourSteps)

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
			Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Status: http.StatusNotFound,
			Name: "the owner's run has no plan",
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

func projectsGoingTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/settings/text-model", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
	}
}

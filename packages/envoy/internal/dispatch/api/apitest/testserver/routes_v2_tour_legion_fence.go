//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func init() { addTourSteps("legion-fence", legionFenceTourSteps) }

const legionStateReadPattern = "/projects/{key}/legion/state-reads/{request}"

func legionFenceTourSteps() []TourStep {
	alice := TourPerson("alice")
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	stateReadProjectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectScope, As: tourLegionDaemon}}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Name: "a raised fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				raise := tour.LegionFenceRaise(t, project, 2)
				if raised := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/projects/{key}/legion/fence"), raise, ""); raised.Code != http.StatusOK {
					t.Fatalf("raise %s's fence to 2: %d %s", project, raised.Code, raised.Body.String())
				}
				return TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return tour.LegionFenceRaise(t, tour.Project(t), 1)
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/daemon-lease", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/check-in", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := tour.stateReadRequest(t, false)
				delete(request.Path, "request")
				request.Body = map[string]any{"build": "tour-build", "podUid": "tour-pod",
					"stateContract": 1, "stateId": "tour-store", "stateRun": "tour-run", "stateSeq": 1}
				return request
			},
			Missing: stateReadProjectMissing,
		},
		{
			Method: http.MethodPut, Pattern: legionStateReadPattern, Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return tour.stateReadRequest(t, true)
			},
			Missing: stateReadProjectMissing,
		},
	}
}

func tourLegionDaemon(t *testing.T, tour *RouteTour, project string) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "a-tour-daemon-token-" + uuid.NewString()
	tour.BrokerSays(token, LiveDaemonTokenOf(caller.Jkt, project))
	return TourCaller{Token: token, Broker: caller}
}

func (tour *RouteTour) LegionFenceRaise(t *testing.T, project string, epoch int64) TourRequest {
	t.Helper()
	return TourRequest{
		Path: map[string]string{"key": project},
		Body: map[string]any{"epoch": epoch},
		As:   tourLegionDaemon(t, tour, project),
	}
}

func (tour *RouteTour) stateReadRequest(t *testing.T, accepted bool) TourRequest {
	t.Helper()
	project, id := tour.Project(t), uuid.NewString()
	lease := "route-tour-state-read-" + project
	pool := tour.Database.Pool
	if _, err := duty.AdvanceGeneration(t.Context(), pool, lease); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, tour.Database, "open the Legion state-read request", `
		insert into legion_state_read_requests (project, request_id, lease, generation, grant_by, epoch, upload_by)
		select $1, $2, name, generation, clock_timestamp() + interval '45 seconds',
			case when $4::boolean then 0 end, case when $4 then clock_timestamp() + interval '60 seconds' end
		from duty_lease_generations where name = $3`, project, id, lease, accepted)
	request := TourRequest{
		Path: map[string]string{"key": project, "request": id},
		As:   tourLegionDaemon(t, tour, project),
	}
	if accepted {
		request.Body = map[string]any{
			"daemon": map[string]any{
				"project": project, "stateId": "tour-store", "stateRun": "tour-run", "stateSeq": 1,
			},
			"settings":  map[string]any{"dispatch_url": apitest.TestServerURL},
			"admission": map[string]any{"cap": 1, "active": []string{}, "waiting": []string{}, "trees": []string{}, "blocked": []any{}, "held": []any{}},
			"issues":    map[string]any{},
		}
	}
	return request
}

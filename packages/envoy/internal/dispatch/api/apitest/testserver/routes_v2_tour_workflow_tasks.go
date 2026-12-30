//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() { AddTourSteps("workflow-tasks", taskWorkflowTourSteps) }

func taskWorkflowTourSteps() []TourStep {
	const issue = "/issues/{key}"
	const task = issue + "/tasks/{task}"
	const launch = issue + "/runs/{run}/launches/{number}"
	steps := []TourStep{{Method: http.MethodGet, Pattern: issue + "/workflow", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: TourPerson("alice")}
		}}}
	steps = append(steps, TourStep{Method: http.MethodGet, Pattern: "/projects/{key}/outside-task-grants", Status: http.StatusOK,
		Missing: []TourMissing{{
			Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound,
			As: func(t *testing.T, tour *RouteTour, project string) TourCaller {
				return OutageByItsDaemon(t, tour, project, nil).As
			},
		}},
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			project := tour.Project(t)
			return TourRequest{Path: map[string]string{"key": project}, As: OutageByItsDaemon(t, tour, project, nil).As}
		}})
	for _, operation := range []struct{ method, path string }{
		{http.MethodPost, task + "/take"}, {http.MethodPost, task + "/release/close"},
		{http.MethodPost, task + "/release/open"}, {http.MethodGet, launch},
		{http.MethodPut, launch + "/execution"}, {http.MethodPost, launch + "/task-text"},
	} {
		missing := TourMissing{Param: "task", Value: "unwritten", Code: apicode.RunReportMissing}
		onLaunch := strings.HasPrefix(operation.path, launch)
		if onLaunch {
			missing = TourMissing{Param: "run", Value: uuid.NewString(), Code: apicode.RunReportMissing}
		}
		steps = append(steps, TourStep{Method: operation.method, Pattern: operation.path, Status: http.StatusOK,
			Missing: []TourMissing{missing}, Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
				rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
				team := uuid.NewString()
				request := TourRequest{Path: map[string]string{"key": issue.Key, "task": "work"}, As: rig.Daemon}
				if operation.path == task+"/take" {
					request.Body = apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
					return request
				}
				attempt := rig.Take(t, "work", team)
				if onLaunch {
					worker := rig.Worker(t, "session-"+uuid.NewString())
					binding := rig.Confirm(t, attempt, team, worker)
					switch operation.path {
					case launch:
						request.As, request.Query = worker, url.Values{"task": {"work"}}
					case launch + "/task-text":
						request.As = worker
						text := TaskTextRig{TaskWorkflowRig: rig, Attempt: attempt, Team: team, Binding: binding, Bound: worker}
						text.Saved(t, "save the toured task's text", worker.Token, map[string]any{"text": "Work.", "plan_id": text.PlanID(t)})
					default:
						request.Body = map[string]any{"team_run": team, "binding_id": binding, "execution_model": "anthropic/claude-opus-5-5"}
					}
					delete(request.Path, "task")
					request.Path["run"], request.Path["number"] = attempt, "1"
					return request
				}
				body := map[string]string{"team_run": team, "attempt": attempt}
				if operation.path == task+"/release/close" {
					request.Body = body
					return request
				}
				closed := apitest.DecodeBody[struct {
					ID string `json:"release_id"`
				}](t, apitest.WantStatus(t, "close the toured task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon, body), http.StatusOK))
				request.Body = map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}
				return request
			}})
	}
	return steps
}

func init() { AddTourSteps("prepared-pull-check", preparedPullTourSteps) }

func preparedPullTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}" + apitest.PreparedPullRoute, Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			request := OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), apitest.PreparedPullBody(issue.Key))
			request.Path["key"] = issue.Key
			return request
		},
	}}
}

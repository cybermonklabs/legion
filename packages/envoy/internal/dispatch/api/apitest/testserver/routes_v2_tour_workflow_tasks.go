//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() { addTourSteps("workflow-tasks", taskWorkflowTourSteps) }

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
	steps = append(steps, taskWorkflowImportTourSteps()...)
	steps = append(steps, workflowWaitTourSteps()...)
	return steps
}

func taskWorkflowImportTourSteps() []TourStep {
	var steps []TourStep
	for _, continuation := range []bool{false, true} {
		pattern := "/issues/{key}/workflow/import"
		if continuation {
			pattern += "/continuation"
		}
		steps = append(steps, TourStep{Method: http.MethodPut, Pattern: pattern, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
				imported, plan, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
				body := map[string]any{
					"import_id": imported,
					"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
						"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false},
							{"id": "default", "role": "tester", "type": "testing", "merges": false}}},
					"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
				}
				if continuation {
					apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), imported, plan, 1)
					worker := rig.Worker(t, "session-"+uuid.NewString())
					const agent = "legion-leg-leg-1-tester"
					run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
					rig.WriteStep(t, issue, run.String(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue.Key))),
						map[string]any{"role": "tester", "type": "testing", "agent": agent}))
					body = map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1,
						"attempt": map[string]any{"id": run.String(), "task": "default", "team_run": team, "current": true,
							"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart,
							"launches": []map[string]any{{"number": 1, "session": worker.Token,
								"binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(), "agent_key": agent,
								"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": apitest.TaskWorkflowHead}}}}}
				}
				return TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: rig.Daemon}
			}})
	}
	return steps
}

func workflowWaitTourSteps() []TourStep {
	var steps []TourStep
	for _, acknowledgement := range []bool{false, true} {
		pattern := "/issues/{key}/workflow/waits/{id}"
		if acknowledgement {
			pattern += "/acknowledgement"
		}
		steps = append(steps, TourStep{Method: http.MethodPut, Pattern: pattern, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				session := "session-" + uuid.NewString()
				fixture := PeopleReviewFixtureFor(t, tour, issue, session, PeopleSession(t, tour, issue, session))
				if acknowledgement {
					ask, wait := fixture.Wait(t)
					fixture.Answer(t, ask, fixture.Person, "Ship the release branch.", nil)
					answer := PeopleAskEvent(t, tour, issue.Key, ask.ID, "ask.answered")
					return TourRequest{Path: map[string]string{"key": issue.Key, "id": wait},
						Body: api.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}, As: fixture.Architect}
				}
				ask := fixture.Open(t)
				opened := PeopleAskEvent(t, tour, issue.Key, ask.ID, "ask.opened")
				return TourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()},
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}, As: fixture.Architect}
			}})
	}
	return steps
}

func init() { addTourSteps("prepared-pull-check", preparedPullTourSteps) }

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

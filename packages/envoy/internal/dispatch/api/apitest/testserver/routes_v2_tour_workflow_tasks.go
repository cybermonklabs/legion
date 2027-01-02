//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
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
	steps = append(steps, TourStep{Method: http.MethodGet, Pattern: "/agents/{session_id}/task", Internal: true, Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue, session := tour.Issue(t), "session-"+uuid.NewString()
			SeedAgentTask(t, tour, issue, session)
			return TourRequest{Path: map[string]string{"session_id": session}, As: TaskWorkflowRig{RouteTour: tour, Issue: issue}.Worker(t, session)}
		}})
	for _, operation := range []struct {
		method, path string
		internal     bool
	}{
		{http.MethodPost, task + "/take", false}, {http.MethodPost, task + "/release/close", false},
		{http.MethodPost, task + "/release/open", false}, {http.MethodGet, launch, false},
		{http.MethodPut, launch + "/execution", false},
		{http.MethodPost, task + "/release", true}, {http.MethodPost, task + "/hand-back", true},
		{http.MethodGet, launch, true}, {http.MethodPut, launch + "/execution", true},
	} {
		missing := TourMissing{Param: "task", Value: "unwritten", Code: apicode.RunReportMissing}
		onLaunch := strings.HasPrefix(operation.path, launch)
		if onLaunch {
			missing = TourMissing{Param: "run", Value: uuid.NewString(), Code: apicode.RunReportMissing}
		}
		steps = append(steps, TourStep{Method: operation.method, Pattern: operation.path, Internal: operation.internal, Status: http.StatusOK,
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
					default:
						request.Body = map[string]any{"team_run": team, "binding_id": binding, "execution_model": "anthropic/claude-opus-5-5"}
					}
					delete(request.Path, "task")
					request.Path["run"], request.Path["number"] = attempt, "1"
					return request
				}
				body := map[string]string{"team_run": team, "attempt": attempt}
				switch operation.path {
				case task + "/release/close":
					request.Body = body
					return request
				case task + "/release":
					request.Body = map[string]any{"state": report.TaskClosed, "team_run": team, "attempt": attempt}
					return request
				case task + "/hand-back":
					// The team never confirmed its launch, so Dispatch holds no binding for it.
					request.Body = map[string]any{"team_run": team, "attempt": attempt, "launch": 1,
						"binding_id": uuid.NewString(), "release_id": uuid.NewString()}
					return request
				}
				closed := apitest.DecodeBody[struct {
					ID string `json:"release_id"`
				}](t, apitest.WantStatus(t, "close the toured task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon, body), http.StatusOK))
				request.Body = map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}
				return request
			}})
	}
	steps = append(steps, TourStep{Method: http.MethodPost, Pattern: task + "/release/open", Name: "by a signed-in person", Status: http.StatusOK,
		Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}, {Param: "task", Value: "unwritten", Code: apicode.RunReportMissing}},
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			person, slot := TourPerson("alice"), apitest.TaskSlotIn(t, *ReadDependencyWorkflow(t, rig).TaskWorkflow, "work").Key
			closed := apitest.DecodeBody[struct {
				ID string `json:"release_id"`
			}](t, apitest.WantStatus(t, "the person closes the toured task that no team took",
				rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot)+"/release/close", person, map[string]any{}), http.StatusOK))
			return TourRequest{Path: map[string]string{"key": issue.Key, "task": slot}, As: person,
				Body: map[string]any{"release_id": closed.ID, "ended": []any{}}}
		}})
	steps = append(steps, TourStep{Method: http.MethodPost, Pattern: task + "/release/open", Name: "with the hand-back act", Status: http.StatusOK,
		Missing: []TourMissing{{Param: "task", Value: "unwritten", Code: apicode.RunReportMissing}},
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			// The team never confirmed its launch, so Dispatch holds no binding for it.
			return TourRequest{Path: map[string]string{"key": issue.Key, "task": "work"}, As: rig.Daemon,
				Body: map[string]any{"team_run": team, "release_id": uuid.NewString(), "ended": []any{},
					"hand_back": map[string]any{"attempt": rig.Take(t, "work", team), "launch": 1, "binding_id": uuid.NewString()}}}
		}})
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

func init() { addTourSteps("workflow-import", workflowImportTourSteps) }

func workflowImportTourSteps() []TourStep {
	const workflowImport = "/issues/{key}/workflow/import"
	importRig := func(t *testing.T, tour *RouteTour) TaskWorkflowRig {
		issue := tour.Issue(t)
		return TaskWorkflowRig{RouteTour: tour, Issue: issue,
			Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	}
	return []TourStep{
		{Method: http.MethodPut, Pattern: workflowImport, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				rig := importRig(t, tour)
				return TourRequest{Path: map[string]string{"key": rig.Issue.Key}, As: rig.Daemon, Body: map[string]any{
					"import_id": uuid.NewString(),
					"plan": map[string]any{
						"id": uuid.NewString(), "source": "default", "generation": 1,
						"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
					},
					"attempts": []map[string]any{{
						"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true,
					}},
				}}
			}},
		{Method: http.MethodPut, Pattern: workflowImport + "/continuation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				rig := importRig(t, tour)
				key := rig.Issue.Key
				team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
				apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
					"import_id": imported,
					"plan": map[string]any{
						"id": plan, "source": "default", "generation": 1,
						"tasks": []map[string]any{
							{"id": "build", "role": "implementer", "merges": false},
							{"id": "default", "role": "tester", "type": "testing", "merges": false},
						},
					},
					"attempts": []map[string]any{{
						"id": uuid.NewString(), "task": "build", "team_run": team, "current": true,
					}},
				}), imported, plan, 1)
				worker := rig.Worker(t, "session-"+uuid.NewString())
				const agent = "legion-leg-leg-1-tester"
				run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")),
					[]byte(key+"/1/default/step/2/1"))
				rig.WriteStep(t, rig.Issue, run.String(), apitest.WithFields(
					apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(key))),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}))
				return TourRequest{Path: map[string]string{"key": key}, As: rig.Daemon, Body: map[string]any{
					"import_id": imported, "plan_id": plan, "generation": 1, "start": 1,
					"attempt": map[string]any{
						"id": run.String(), "task": "default", "team_run": team, "current": true,
						"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2,
						"started_at": apitest.StepStart,
						"launches": []map[string]any{{
							"number": 1, "session": worker.Token,
							"binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(), "agent_key": agent,
							"placement": map[string]any{
								"workspace": "issue", "place_key": "legion/" + key, "revision": apitest.TaskWorkflowHead,
							},
						}},
					},
				}}
			}},
	}
}

func init() { addTourSteps("workflow-waits", workflowWaitTourSteps) }

func workflowWaitTourSteps() []TourStep {
	const wait = "/issues/{key}/workflow/waits/{id}"
	reviewFixture := func(t *testing.T, tour *RouteTour) PeopleReviewFixture {
		issue := tour.Issue(t)
		session := "session-" + uuid.NewString()
		return PeopleReviewFixtureFor(t, tour, issue, session, PeopleSession(t, tour, issue, session))
	}
	return []TourStep{
		{Method: http.MethodPut, Pattern: wait, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				f := reviewFixture(t, tour)
				ask := f.Open(t)
				opened := PeopleAskEvent(t, tour, f.Issue.Key, ask.ID, "ask.opened")
				return TourRequest{Path: map[string]string{"key": f.Issue.Key, "id": uuid.NewString()}, As: f.Architect,
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
			}},
		{Method: http.MethodPut, Pattern: wait + "/acknowledgement", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				f := reviewFixture(t, tour)
				ask, declared := f.Wait(t)
				f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
				answer := PeopleAskEvent(t, tour, f.Issue.Key, ask.ID, "ask.answered")
				return TourRequest{Path: map[string]string{"key": f.Issue.Key, "id": declared}, As: f.Architect,
					Body: legion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.WorkflowWaitMissing}}},
		{Method: http.MethodPost, Pattern: "/issues/{key}/waits/{id}/end", Internal: true, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				f := reviewFixture(t, tour)
				ask, declared := f.Wait(t)
				f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
				answer := PeopleAskEvent(t, tour, f.Issue.Key, ask.ID, "ask.answered")
				return TourRequest{Path: map[string]string{"key": f.Issue.Key, "id": declared}, As: f.Architect,
					Body: report.WaitEnd{AnswerEvent: answer.ID, Disposition: "received"}}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.WorkflowWaitMissing}}},
	}
}

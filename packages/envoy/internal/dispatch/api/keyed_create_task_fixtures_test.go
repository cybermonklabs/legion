//go:build testhooks

package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func taskCreateProofFixtures() []createProofFixture {
	fixtures := []createProofFixture{
		{
			Route: "PUT /api/v2/issues/{key}/workflow/import", Variant: "plan-and-current-attempt", Status: http.StatusOK,
			Primary:         []string{"workflow_task_imports", "workflow_nodes", "workflow_task_attempts"},
			Source:          "route_callers_requests_test.go: callerWorkflowImport; task_cutover_atomic_import_test.go: checkImportReceipt",
			NaturalIdentity: "one import and plan per issue; the receipt names the import and the selected plan",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue := tour.issue(t)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key}, As: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As,
					Body: map[string]any{
						"import_id": uuid.NewString(),
						"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
							"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
						"attempts": []map[string]any{{"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true}},
					}}
			},
			Change: func(t *testing.T, request tourRequest) tourRequest {
				t.Helper()
				body := createProofObject(t, request.Body)
				body["import_id"] = uuid.NewString()
				request.Body = body
				return request
			},
			Before: func(t *testing.T, _ *routeTour, request tourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
				input := createProofObject(t, request.Body)
				return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow, _ []createProofEvent) {
					answer := createProofAnswer(t, first)
					if answer["import_id"] != input["import_id"] || answer["plan_id"] != input["plan"].(map[string]any)["id"] {
						t.Fatalf("import receipt %+v does not name the submitted import and plan %+v", answer, input)
					}
					attempt := input["attempts"].([]any)[0].(map[string]any)["id"]
					if !containsCreateProofRow(rows, "workflow_task_attempts", "id", attempt) {
						t.Fatalf("import receipt has no independently stored submitted attempt %v: %v", attempt, rows)
					}
				}
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/import/continuation", Variant: "rollback-started-worker", Status: http.StatusOK,
			Primary:         []string{"workflow_task_import_continuations", "workflow_task_attempts", "workflow_run_launches"},
			Source:          "route_callers_requests_test.go: callerWorkflowImport; workflowstore.TaskWorkflow.ContinueImport",
			NaturalIdentity: "the import and positional run identify one continuation, attempt and launch",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue := tour.issue(t)
				rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
				team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
				checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, map[string]any{
					"import_id": imported,
					"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
						"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false},
							{"id": "default", "role": "tester", "type": "testing", "merges": false}}},
					"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
				}), imported, plan, 1)
				worker := rig.worker(t, "session-"+uuid.NewString())
				const agent = "legion-leg-leg-1-tester"
				run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
				rig.writeStep(t, issue, run.String(), withFields(implementerStart(daemonSessionOf(legionProjectOf(issue.Key))),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}))
				launch := map[string]any{"number": 1, "session": worker.Token, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
					"agent_key": agent, "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": taskWorkflowHead}}
				return tour, tourRequest{Path: map[string]string{"key": issue.Key}, As: rig.daemon, Body: map[string]any{
					"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": map[string]any{
						"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
						"legacy_task": "default", "legacy_place": 2, "started_at": stepStart, "launches": []map[string]any{launch},
					},
				}}
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", Variant: "person-answer-wait", Status: http.StatusOK,
			Primary:         []string{"workflow_people_waits"},
			Source:          "workflow_people_test.go: newPeopleReviewFixture, peopleReviewFixture.open; workflow_people.go: declareWorkflowWait",
			NaturalIdentity: "the caller supplies a wait UUID for one ask revision",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newPeopleReviewFixture(t)
				ask := f.open(t)
				opened := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.opened")
				return f.tour, tourRequest{Path: map[string]string{"key": f.issue.Key, "id": uuid.NewString()}, As: f.architect,
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
			},
			Change: func(t *testing.T, request tourRequest) tourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				body["deadline"] = time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
				request.Body = body
				return request
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", Variant: "task-launch-wait", Status: http.StatusOK,
			Primary:         []string{"workflow_task_waits"},
			Source:          "workflow_tasks_test.go: taskWorkflowRig; workflow_task_waits.go: writeTaskWorkflowWait; workflowstore.DeclareTaskWait",
			NaturalIdentity: "the project's daemon supplies a wait UUID for the exact current attempt and launch",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue := tour.issue(t)
				rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
				rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
				team := uuid.NewString()
				attempt := rig.take(t, "work", team)
				worker := rig.worker(t, "session-"+uuid.NewString())
				binding := rig.confirm(t, attempt, team, worker)
				return tour, tourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()}, As: rig.daemon,
					Body: map[string]any{"task_wait": report.TaskWaitDeclaration{
						TaskWaitProof: report.TaskWaitProof{Task: "default/work", Attempt: attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding},
						WaitingOn:     "The dependent build", WakeAt: time.Now().UTC().Add(time.Hour),
					}}}
			},
			Change: func(t *testing.T, request tourRequest) tourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				declaration := body["task_wait"].(report.TaskWaitDeclaration)
				declaration.WaitingOn = "The changed dependent build"
				body["task_wait"] = declaration
				request.Body = body
				return request
			},
		},
	}
	for index := range fixtures {
		f := &fixtures[index]
		f.ExpectEvents = func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
			return func(t *testing.T, _ *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
				kind, payload := report.TaskChangedEvent, map[string]any{"task": ""}
				if f.Variant == "person-answer-wait" {
					body := createProofObject(t, request.Body)
					kind, payload = "workflow.wait.declared", map[string]any{"wait_id": request.Path["id"], "ask_id": body["ask_id"], "ask_revision": body["ask_revision"]}
				} else if f.Variant == "task-launch-wait" {
					payload["task"] = "default/work"
				}
				return []createProofExpectedEvent{createProofEventFields(kind, "issue:"+request.Path["key"], payload)}
			}
		}
	}
	return fixtures
}

func containsCreateProofRow(rows []createProofRow, table, field string, value any) bool {
	for _, row := range rows {
		if row.Table == table && row.Body[field] == value {
			return true
		}
	}
	return false
}

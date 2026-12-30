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
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_nodes": 1, "workflow_task_attempts": 1, "workflow_task_slots": 1},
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
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", Variant: "person-answer-wait", Status: http.StatusOK,
			Stores: map[string]int{"workflow_people_waits": 1},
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
			Stores: map[string]int{"workflow_task_waits": 1},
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
	fixtures = append(fixtures, continuationCreateProofFixtures()...)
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

func continuationCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, launch := range []struct {
		variant, result, verdict string
		stores                   map[string]int
	}{
		{variant: "rollback-started-worker"},
		{"launch-with-its-report", "passed", "pass", map[string]int{"workflow_run_reports": 1}},
		{"failed-test-of-a-delivered-input", "failed", "fail", map[string]int{"workflow_run_reports": 1, "workflow_task_attempt_inputs": 1, "workflow_task_defects": 1}},
		{"failed-test-of-an-open-input", "failed", "fail", map[string]int{"workflow_run_reports": 1, "workflow_task_attempt_inputs": 1, "workflow_task_attempts": 2, "workflow_task_failure_rounds": 1}},
	} {
		stores := map[string]int{"workflow_task_import_continuations": 1, "workflow_task_attempts": 1, "workflow_run_launches": 1}
		maps.Copy(stores, launch.stores)
		fixtures = append(fixtures, createProofFixture{
			Route: "PUT /api/v2/issues/{key}/workflow/import/continuation", Variant: launch.variant, Status: http.StatusOK, Stores: stores, Names: createProofGeneratedSlots(1),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t)
				rig, tour, issue := f.taskWorkflowRig, f.routeTour, f.issue
				team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
				tester := map[string]any{"id": "default", "role": "tester", "type": "testing", "merges": false}
				build, earlier := map[string]any{"id": "build", "role": "implementer", "merges": false},
					map[string]any{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}
				if launch.verdict == "fail" {
					if stores["workflow_task_defects"] > 0 {
						recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
					}
					tester["attests"], build = []string{"join"}, joinedTask()
					earlier = createProofImportedAttempt(issue.Key, uuid.NewString(), "join", team, f.worker(t, "session-keyed-joiner").Token,
						map[string]any{"verdict": "pass", "commit": taskWorkflowHead, "pull_request": map[string]any{"repository": settlementRepo, "number": settlementPull}})
				}
				checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, map[string]any{
					"import_id": imported, "attempts": []map[string]any{earlier},
					"plan": map[string]any{"id": plan, "source": "default", "generation": 1, "tasks": []map[string]any{build, tester}},
				}), imported, plan, 1)
				worker := rig.worker(t, "session-"+uuid.NewString())
				const agent = "legion-leg-leg-1-tester"
				run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
				step, commits := withFields(implementerStart(daemonSessionOf(legionProjectOf(issue.Key))),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}), map[string]any{"start_commit": taskWorkflowHead}
				attempt := map[string]any{
					"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
					"legacy_task": "default", "legacy_place": 2, "started_at": stepStart, "launches": []map[string]any{{
						"number": 1, "session": worker.Token, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(), "agent_key": agent,
						"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": taskWorkflowHead},
					}},
				}
				if launch.verdict == "fail" {
					attempt["inputs"] = []map[string]any{{"attempt": earlier["id"], "attests": true}}
				}
				if launch.result != "" {
					const body = `{"tested":"HEAD"}`
					var handoff string
					if err := tour.database.Pool.QueryRow(t.Context(), `insert into handoffs (issue_key, phase, version, body, author, step_session)
						values ($1, 'test', 1, $3, jsonb_build_object('kind', 'session', 'id', $2::text), $2) returning id::text`, issue.Key, worker.Token, body).Scan(&handoff); err != nil {
						t.Fatal(err)
					}
					maps.Copy(step, map[string]any{"ended_at": stepEnd, "result": launch.result, "report": handoff, "session": worker.Token})
					commits["end_commit"] = taskWorkflowHead
					attempt["report"] = map[string]any{"id": uuid.NewSHA1(run, []byte("settled report")).String(), "issue": issue.Key, "run": run.String(), "launch": 1,
						"session": worker.Token, "summary": "Tested", "body": body, "verdict": launch.verdict, "commit": taskWorkflowHead,
						"status": "applied", "handoff_id": handoff, "handoff_version": 1}
				}
				rig.writeStep(t, issue, run.String(), step)
				wantStatus(t, "record the commits of the earlier step", rig.send(t, rig.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
					stepWriteOf(issue, run.String(), commits), ""), http.StatusOK)
				continued := map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": attempt}
				return tour, tourRequest{Path: map[string]string{"key": issue.Key}, As: rig.daemon, Body: continued}
			},
		})
	}
	return fixtures
}

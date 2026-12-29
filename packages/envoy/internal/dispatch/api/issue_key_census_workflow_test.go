//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func issueKeyWorkflowBodyRows() []issueKeyRow {
	row := func(route, field string, status int, code string, base func(*testing.T, *routeTour, apiRoute) (string, tourRequest), mutate func(map[string]any, string)) issueKeyRow {
		namesKey := field == "folded_into" || code == "PLAN_INPUT" && !strings.Contains(field, "qualified_needs")
		return issueKeyRow{route: route, field: field, status: status, code: code, namesKey: namesKey, base: base, mutate: mutate, control: true}
	}
	var rows []issueKeyRow
	for _, version := range []string{"v1", "v2"} {
		rows = append(rows, row("PATCH /api/"+version+"/issues/{key}", "folded_into", http.StatusBadRequest, "INVALID_ISSUE", issueKeyFoldBase, setting(map[string]any{"folded_into": "$"})))
		for _, field := range []string{"tasks[].child_issue", "tasks[].needs[]"} {
			rows = append(rows, row("PUT /api/"+version+"/issues/{key}/plans/{id}", field, http.StatusBadRequest, "PLAN_INPUT", issueKeyPlanBase, func(body map[string]any, unborn string) {
				task := issueKeyObject(body, "tasks")
				if field == "tasks[].child_issue" {
					task["child_issue"] = unborn
				} else {
					task["needs"] = []any{"dispatch://" + unborn}
				}
			}))
		}
	}
	const take = "POST /api/v2/issues/{key}/tasks/{task}/take"
	rows = append(rows,
		row(take, "team_issue", http.StatusForbidden, "RUN_REPORT_FORBIDDEN", fromStep("", pathIssueProject), setting(map[string]any{"team_issue": "$"})),
		row(take, "dependency_inputs[].issue", http.StatusConflict, "RUN_REPORT_CONFLICT", fromStep("", pathIssueProject), setting(map[string]any{
			"dependency_inputs": []any{map[string]any{"issue": "$", "evidence": "earlier-result"}},
		})),
	)
	base := func(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
		request := issueKeyImportRequest(t, tour)
		return pathIssueProject(request), request
	}
	const imported = "PUT /api/v2/issues/{key}/workflow/import"
	rows = append(rows,
		row(imported, "plan.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", base, setting(map[string]any{"plan.issue": "$"})),
		row(imported, "attempts[].report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", base, func(body map[string]any, unborn string) {
			issueKeyObject(body, "attempts", "report")["issue"] = unborn
		}),
	)
	for _, field := range []string{"child_issue", "dependency_inputs[].issue", "needs[]", "qualified_needs[].issue", "qualified_needs[].reference"} {
		dependencyBase := base
		if field == "child_issue" || field == "dependency_inputs[].issue" {
			dependencyBase = func(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
				request := issueKeyImportRequest(t, tour)
				body := tourBodyMap(t, request.Body)
				for _, value := range issueKeyObject(body, "plan")["tasks"].([]any) {
					task := value.(map[string]any)
					delete(task, "needs")
					delete(task, "qualified_needs")
					if field == "child_issue" {
						delete(task, "dependency_inputs")
					} else {
						delete(task, "child_issue")
					}
				}
				request.Body = body
				return pathIssueProject(request), request
			}
		}
		rows = append(rows, row(imported, "plan.tasks[]."+field, http.StatusBadRequest, "PLAN_INPUT", dependencyBase, func(body map[string]any, unborn string) {
			task := issueKeyObject(body, "plan", "tasks")
			switch field {
			case "child_issue":
				task["child_issue"] = unborn
			case "dependency_inputs[].issue":
				issueKeyObject(task, "dependency_inputs")["issue"] = unborn
			case "qualified_needs[].issue":
				issueKeyObject(task, "qualified_needs")["issue"] = unborn
			case "qualified_needs[].reference":
				task["qualified_needs"] = append(task["qualified_needs"].([]any), map[string]any{
					"reference": "dispatch://" + unborn, "issue": issueKeyObject(body, "plan")["issue"],
				})
			case "needs[]":
				reference := "dispatch://" + unborn
				task["needs"] = []any{reference}
				need := issueKeyObject(task, "qualified_needs")
				need["reference"], need["issue"] = reference, unborn
			}
		}))
	}
	return append(rows, row("PUT /api/v2/issues/{key}/workflow/import/continuation", "attempt.report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT",
		func(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
			request := issueKeyContinuationRequest(t, tour)
			return pathIssueProject(request), request
		}, func(body map[string]any, unborn string) {
			issueKeyObject(body, "attempt", "report")["issue"] = unborn
		}))
}

func issueKeyObject(body map[string]any, path ...string) map[string]any {
	for _, part := range path {
		value := body[part]
		if list, ok := value.([]any); ok {
			value = list[0]
		}
		body = value.(map[string]any)
	}
	return body
}

func issueKeyPlanBase(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
	t.Helper()
	issue := tour.issue(t)
	request := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), map[string]any{
		"source": "default", "generation": 1,
		"tasks": []any{map[string]any{"id": "work", "role": "implementer", "merges": false}},
	})
	request.Path = map[string]string{"key": issue.Key, "id": uuid.NewString()}
	return legionProjectOf(issue.Key), request
}

func issueKeyFoldBase(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
	t.Helper()
	parent := tour.issue(t)
	project := legionProjectOf(parent.Key)
	wantStatus(t, "manage the fold's parent", dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+parent.Key,
		map[string]any{"labels": []string{"legion"}}, "alice"), http.StatusOK)
	session := "session-" + uuid.NewString()
	publication := roleHolderPublication(parent, []issueRoleHolder{architectOf(session)})
	publication.As = outageByItsDaemon(t, tour, project, nil).As
	wantStatus(t, "assign the parent's proven architect", tour.send(t, tour.requireMounted(t, http.MethodPut, "/issues/{key}/role-holder-set"), publication, ""), http.StatusOK)
	architect := peopleSession(t, tour, parent, session)
	wantStatus(t, "move the managed parent to testing", peopleRequest(t, tour, http.MethodPatch, "/api/v1/issues/"+parent.Key,
		architect, map[string]any{"status": "testing"}), http.StatusOK)
	child := createChildIssue(t, tour.handler, project, parent.Key, "The child work will move to another issue.\n")
	wantStatus(t, "move the child to testing", dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
		map[string]any{"status": "testing"}, "alice"), http.StatusOK)
	carrier := tour.issue(t)
	return project, tourRequest{
		Path: map[string]string{"key": child.Key}, As: architect,
		Body: map[string]any{"status": "done", "folded_into": carrier.Key,
			"fold_reason": "The receiving issue carries the remaining work.", "expected_sequence": issueLastSeq(t, tour.database, child.Key)},
	}
}

func issueKeyImportRequest(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	issue := tour.issue(t)
	project := legionProjectOf(issue.Key)
	child := createChildIssue(t, tour.handler, project, issue.Key, "The imported plan delegates this existing child.\n")
	attempt, binding, session := uuid.NewString(), uuid.NewString(), "session-0123456789abcdef"
	reference := "dispatch://" + issue.Key + "/tasks/default/source"
	request := outageByItsDaemon(t, tour, project, map[string]any{
		"import_id": uuid.NewString(),
		"plan": map[string]any{
			"id": uuid.NewString(), "issue": issue.Key, "source": "default", "generation": 1,
			"tasks": []any{
				map[string]any{"id": "work", "role": "implementer", "merges": false,
					"needs": []any{reference}, "qualified_needs": []any{map[string]any{"reference": reference, "issue": issue.Key, "task_key": "default/source"}},
					"dependency_inputs": []any{map[string]any{"issue": child.Key, "task_key": "default/earlier", "attempt": uuid.NewString(),
						"repository": "acme/earlier", "revision": taskWorkflowHead, "evidence": "earlier-result"}}},
				map[string]any{"id": "delegate", "role": "implementer", "merges": false, "child_issue": child.Key},
				map[string]any{"id": "source", "role": "implementer", "merges": false},
			},
		},
		"attempts": []any{map[string]any{
			"id": attempt, "task": "work", "team_run": uuid.NewString(), "current": false,
			"launches": []any{map[string]any{"number": 1, "session": session, "binding_id": binding, "retired": true,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/work"}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue.Key, "run": attempt, "launch": 1, "session": session,
				"status": "historical", "summary": "Earlier work", "body": "{}", "commit": taskWorkflowHead},
		}},
	})
	request.Path = map[string]string{"key": issue.Key}
	return request
}

func issueKeyContinuationRequest(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	issue := tour.issue(t)
	rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
	team, plan, imported, build := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker := rig.worker(t, "session-0123456789abcdef")
	var task string
	if err := tour.database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 2)::text)`, issue.Key).Scan(&task); err != nil {
		t.Fatal(err)
	}
	original := map[string]any{"import_id": imported, "team_run": team,
		"plan": map[string]any{"id": plan, "source": "default", "generation": 1, "tasks": []any{
			map[string]any{"id": "default", "role": "implementer", "merges": false},
			map[string]any{"id": task, "role": "tester", "type": "testing", "merges": false, "workspace": "issue", "model": "provider/test",
				"needs": []string{"default"}, "attests": []string{"default"}},
		}},
		"attempts": []any{map[string]any{"id": build, "task": "default", "team_run": team, "current": true, "decision": "pass",
			"launches": []any{map[string]any{"number": 1, "session": "session-first-worker", "binding_id": uuid.NewString(),
				"agent_key": "implementer", "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue.Key, "run": build, "launch": 1, "session": "session-first-worker",
				"status": "applied", "summary": "Built", "body": "", "commit": taskWorkflowHead}}},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, original), imported, plan, 1)
	id := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
	binding, agent := uuid.NewSHA1(id, []byte("launch/1")).String(), "legion-leg-leg-1-tester"
	var handoff string
	if err := tour.database.Pool.QueryRow(t.Context(), `insert into handoffs (issue_key, phase, version, body, author, step_session)
		values ($1,'test',1,'{"tested":"HEAD"}',jsonb_build_object('kind','session','id',$2::text),$2) returning id::text`, issue.Key, worker.Token).Scan(&handoff); err != nil {
		t.Fatal(err)
	}
	step := withFields(implementerStart(daemonSessionOf(legionProjectOf(issue.Key))), map[string]any{
		"role": "tester", "type": "testing", "agent": agent, "ended_at": stepEnd, "result": "passed", "report": handoff, "session": worker.Token,
	})
	rig.writeStep(t, issue, id.String(), step)
	wantStatus(t, "publish the earlier daemon's checkout commits", tour.send(t, tour.requireMounted(t, http.MethodPut, "/issues/{key}/steps/{id}/commit-set"),
		stepWriteOf(issue, id.String(), map[string]any{"start_commit": taskWorkflowHead, "end_commit": taskWorkflowHead}), ""), http.StatusOK)
	return tourRequest{Path: map[string]string{"key": issue.Key}, As: rig.daemon, Body: map[string]any{
		"import_id": imported, "plan_id": plan, "generation": 1, "start": 1,
		"attempt": map[string]any{"id": id.String(), "task": task, "team_run": team, "current": true, "role": "tester", "type": "testing",
			"legacy_task": "default", "legacy_place": 2, "started_at": stepStart, "inputs": []any{map[string]any{"attempt": build, "attests": true}},
			"launches": []any{map[string]any{"number": 1, "binding_id": binding, "agent_key": agent, "session": worker.Token,
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": taskWorkflowHead}}},
			"report": map[string]any{"id": uuid.NewSHA1(id, []byte("settled report")).String(), "run": id.String(), "issue": issue.Key,
				"launch": 1, "session": worker.Token, "summary": "Tested", "body": `{"tested":"HEAD"}`, "verdict": "pass", "commit": taskWorkflowHead,
				"status": "applied", "handoff_id": handoff, "handoff_version": 1}},
	}}
}

func TestIssueKeyCensusImportKeepsHistoricalDependenciesAndChildren(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	request := issueKeyImportRequest(t, tour)
	route := tour.mountedRoute(t, "PUT /api/v2/issues/{key}/workflow/import")
	body := tourBodyMap(t, request.Body)
	child := issueKeyObject(body, "plan", "tasks", "dependency_inputs")["issue"].(string)
	var expected report.TaskDependencyResult
	encoded, err := json.Marshal(issueKeyObject(body, "plan", "tasks", "dependency_inputs"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &expected); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		wantStatus(t, "import and replay the historical child and dependency snapshot", tour.send(t, route, request, ""), http.StatusOK)
		plan, err := workflowstore.NewestPlan(t.Context(), tour.database.Pool, request.Path["key"])
		if err != nil || plan == nil || len(plan.Tasks) != 3 || plan.Tasks[1].ChildIssue != child ||
			!reflect.DeepEqual(plan.Tasks[0].DependencyInputs, []report.TaskDependencyResult{expected}) {
			t.Fatalf("the import changed its historical child or dependency: %+v, %v", plan, err)
		}
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), tour.database.Pool, request.Path["key"])
		if err != nil || len(workflow.Attempts) != 1 || !reflect.DeepEqual(workflow.Attempts[0].Definition.DependencyInputs, []report.TaskDependencyResult{expected}) {
			t.Fatalf("the import changed the attempt's historical dependency: %+v, %v", workflow, err)
		}
	}
}

func issueKeyAcceptControl(t *testing.T, tour *routeTour, row issueKeyRow, route apiRoute, request tourRequest) {
	t.Helper()
	wantStatus(t, "accept the request with its existing references", tour.send(t, route, request, ""), http.StatusOK)
	if strings.Contains(row.route, "/workflow/import") {
		wantStatus(t, "replay the exact import with its existing references", tour.send(t, route, request, ""), http.StatusOK)
	}
}

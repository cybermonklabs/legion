//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func fenceTaskRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	rig, memory := newFenceRowsRig(t, testServerOptions{})
	const architect, repository = "session-architect", "acme/source"
	daemon := daemonSessionOf(fenceTestProject)
	file := func(title string) string {
		return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": title, "force": true,
		})).Key
	}
	issue, borrower, queued := rig.issues[fenceTestProject], file("The team that takes another issue's task"), file("The queued issue")
	source := rig.issues[fenceOtherProject]
	team, planID, admission := uuid.NewString(), uuid.NewString(), "legion:admission:"+uuid.NewString()
	implementer := map[string]any{"id": "implementer", "role": "implementer", "type": "implementation", "needs": []string{}}
	tester := map[string]any{"id": "tester", "role": "tester", "type": "testing", "needs": []string{"implementer"}, "attests": []string{"implementer"}}
	var document string

	activate := func(t *testing.T, key string) {
		t.Helper()
		rig.handOver(t, key, "in_progress")
		wantStatus(t, "publish the architect of "+key, rig.serve(rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+key+"/role-holder-session-set", 2,
			map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect}}, "actor": daemon})), http.StatusOK)
	}
	workflow := func(t *testing.T, key string) issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the workflow of "+key,
			rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil), http.StatusOK))
	}
	slot := func(t *testing.T, key string) workflowstore.TaskSlot {
		t.Helper()
		return taskSlotIn(t, *workflow(t, key).TaskWorkflow, "implementer")
	}
	taskWrite := func(t *testing.T, key, taskKey, operation string, body map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, "/api/v2/issues/"+key+"/tasks/"+url.PathEscape(taskKey)+operation, 2, body)
	}
	putPlan := func(t *testing.T, fields map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+planID, 2, withFields(map[string]any{
			"generation": 1, "plan_group": "owner", "production_check_role": "tester",
			"plan_attempt": workflow(t, issue).PlanCustody.Attempt, "architect_session": architect, "actor": daemon,
		}, fields))
	}

	return rig, memory, []fenceRouteWrite{
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", also: "the issue's plan task",
			before: func(t *testing.T) { activate(t, issue) }, request: func(t *testing.T) *http.Request {
				return taskWrite(t, issue, workflowstore.PlanningTaskKey, "/take", takeTaskBody(team, uuid.NewString(), workflow(t, issue).PlanCustody.ReadinessRevision))
			}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				grant := decodeBody[report.TaskGrant](t, response)
				if grant.Attempt == "" || workflow(t, issue).PlanCustody.Attempt != grant.Attempt {
					t.Fatalf("the admitted plan take left no matching custody: %s", response.Body.String())
				}
			}},
		{route: "PUT /api/v2/issues/{key}/plans/{id}", request: func(t *testing.T) *http.Request {
			return putPlan(t, map[string]any{"source": "default", "tasks": []any{implementer, tester}})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if selected := workflow(t, issue).TaskWorkflow; selected == nil || len(selected.Tasks) == 0 {
				t.Fatalf("the admitted plan selected no task slots: %s", response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", request: func(t *testing.T) *http.Request {
			ready := slot(t, issue)
			return taskWrite(t, issue, ready.Key, "/take", takeTaskBody(team, uuid.NewString(), ready.ReadinessRevision))
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			grant := decodeBody[report.TaskGrant](t, response)
			if grant.Attempt == "" || slot(t, issue).Attempt != grant.Attempt {
				t.Fatalf("the admitted take left no matching attempt: %s", response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/release/close", request: func(t *testing.T) *http.Request {
			held := slot(t, issue)
			return taskWrite(t, issue, held.Key, "/release/close", map[string]any{"team_run": team, "attempt": held.Attempt})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			release := decodeBody[report.TaskRelease](t, response)
			if held := slot(t, issue); held.ClosedAt == nil || release.ReleaseID == "" || held.ReleaseID != release.ReleaseID {
				t.Fatalf("the admitted close left no matching release: %s", response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/release/open", request: func(t *testing.T) *http.Request {
			closed := slot(t, issue)
			return taskWrite(t, issue, closed.Key, "/release/open", map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []any{}})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if held := slot(t, issue); held.ClosedAt != nil || held.Attempt != "" || held.ReleaseID == "" {
				t.Fatalf("the admitted open retained custody: %s", response.Body.String())
			}
		}},
		{route: "PUT /api/v2/issues/{key}/plans/{id}", also: "the owner's plan that cancels a task", before: func(t *testing.T) {
			writer := liveNamedToken(rig.caller.jkt)
			writer.Session, writer.Projects = architect, []string{fenceTestProject}
			rig.broker.Says(architect, writer)
			path := "/api/v1/issues/" + issue + "/artifacts"
			uploaded := rig.serve(rig.caller.presenting(t, http.MethodPost, path, architect, map[string]any{
				"name": "plan.md", "content": ":::plan_task{#implementer}\nBuild the work.\n:::\n",
				"precondition": uploadBaseNamed(t, rig.handler, path, "plan.md"),
			}))
			document = decodeBody[uploadedArtifact](t, wantStatus(t, "the architect writes the plan", uploaded, http.StatusCreated)).Artifact.ID
		}, request: func(t *testing.T) *http.Request {
			return putPlan(t, map[string]any{"source": "owner", "artifact_id": document, "version": 1, "tasks": []any{implementer},
				"cancellations": []map[string]string{{"task": "tester", "reason": "The implementer's own checks cover the work."}}})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if !taskSlotIn(t, *workflow(t, issue).TaskWorkflow, "tester").Cancelled {
				t.Fatalf("the admitted owner's plan did not cancel the tester: %s", response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", also: "another project's task, with the team's own plan task", before: func(t *testing.T) {
			setDefaultRepository(t, rig.handler, fenceOtherProject, repository)
			wantStatus(t, "FENCEB's daemon selects its task plan", rig.serve(rig.caller.presenting(t, http.MethodPut,
				"/api/v2/issues/"+source+"/plans/"+uuid.NewString(), fenceDaemonTokenOf(fenceOtherProject), map[string]any{
					"generation": 1, "source": "default", "tasks": []any{implementer}, "actor": daemonSessionOf(fenceOtherProject),
				})), http.StatusOK)
			activate(t, borrower)
		}, request: func(t *testing.T) *http.Request {
			ready := slot(t, source)
			return taskWrite(t, source, ready.Key, "/take", outsideTaskTakeBody(borrower, uuid.NewString(), ready.ReadinessRevision, repository, "implementer"))
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			grant := decodeBody[report.TaskGrant](t, response)
			if grant.Attempt == "" || slot(t, source).Attempt != grant.Attempt || workflow(t, borrower).PlanCustody.Attempt == "" {
				t.Fatalf("the outside take did not store both custodians: %s", response.Body.String())
			}
		}},
		{route: "PATCH /api/v1/issues/{key}", also: "a checked admission under an Idempotency-Key", key: admission,
			before: func(t *testing.T) { rig.handOver(t, queued, "todo") }, request: func(t *testing.T) *http.Request {
				return rig.admissionWrite(t, queued, 2, issueLastSeq(t, rig.database, queued), admission)
			}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				answer := decodeBody[issuePatchAnswer](t, response)
				if !answer.AdmissionChecked || answer.Status != "in_progress" {
					t.Fatalf("the matching-epoch request did not admit the issue: %s", response.Body.String())
				}
			}},
		{route: "PATCH /api/v1/issues/{key}", also: "an admission check without a key", reads: true, request: func(t *testing.T) *http.Request {
			return rig.admissionWrite(t, queued, 2, issueLastSeq(t, rig.database, queued), "")
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if !decodeBody[issuePatchAnswer](t, response).AdmissionChecked {
				t.Fatalf("the admission check was not made: %s", response.Body.String())
			}
		}},
	}
}

func (rig *fenceRig) handOver(t *testing.T, issue, status string) {
	t.Helper()
	wantStatus(t, "hand "+issue+" to Legion in "+status, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"labels_add": []string{"legion"}, "status": status}), http.StatusOK)
}

func (rig *fenceRig) admissionWrite(t *testing.T, issue string, epoch int64, sequence int, key string) *http.Request {
	t.Helper()
	body := map[string]any{"expected_sequence": sequence, "check_admission": true, "actor": daemonSessionOf(fenceTestProject)}
	if key != "" {
		body["status"] = "in_progress"
	}
	request := rig.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+issue, epoch, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

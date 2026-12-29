//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARaiseRefusesEachTaskCustodyWriteBeforeItCommits: TestARaiseRefusesEachDaemonRouteBeforeItCommits's
// proof for the writes by which FENCEA's daemon selects a task plan and holds, closes and opens its
// tasks, and for the keyed write that admits a queued issue. In the order the daemon sends them, each
// row's state is made by the write of the row before it, sent again at the fence's epoch, a take with
// the request the daemon saved: the take of the issue's plan task, the default task plan under that
// take, the take of a task, the close and the open of its release. The extra scenarios are the owner's
// plan that cancels a task, whose answer a repeat is given, and the take of a task of FENCEB for an
// issue of FENCEA, which takes that issue's own plan task in the same transaction and is held to
// FENCEA's fence. A refused write leaves no attempt, take request, release, plan, cancellation answer,
// event or recovery point.
func TestARaiseRefusesEachTaskCustodyWriteBeforeItCommits(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, files: memory})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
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
	var planTake, taskTake map[string]any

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
	landed := func(what string, write func(t *testing.T) *http.Request) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			wantStatus(t, what+" at fence 2", rig.serve(write(t)), http.StatusOK)
		}
	}
	taskWrite := func(t *testing.T, key, task, operation string, body map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, "/api/v2/issues/"+key+"/tasks/"+task+operation, 2, body)
	}
	putPlan := func(t *testing.T, fields map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+planID, 2, withFields(map[string]any{
			"generation": 1, "plan_group": "owner", "production_check_role": "tester",
			"plan_attempt": workflow(t, issue).PlanCustody.Attempt, "architect_session": architect, "actor": daemon,
		}, fields))
	}

	takePlan := func(t *testing.T) *http.Request {
		if planTake == nil {
			planTake = takeTaskBody(team, uuid.NewString(), workflow(t, issue).PlanCustody.ReadinessRevision)
		}
		return taskWrite(t, issue, workflowstore.PlanningTaskKey, "/take", planTake)
	}
	putDefaultPlan := func(t *testing.T) *http.Request {
		return putPlan(t, map[string]any{"source": "default", "tasks": []any{implementer, tester}})
	}
	takeTask := func(t *testing.T) *http.Request {
		ready := slot(t, issue)
		if taskTake == nil {
			taskTake = takeTaskBody(team, uuid.NewString(), ready.ReadinessRevision)
		}
		return taskWrite(t, issue, ready.Key, "/take", taskTake)
	}
	closeTask := func(t *testing.T) *http.Request {
		held := slot(t, issue)
		return taskWrite(t, issue, held.Key, "/release/close", map[string]any{"team_run": team, "attempt": held.Attempt})
	}
	openTask := func(t *testing.T) *http.Request {
		closed := slot(t, issue)
		return taskWrite(t, issue, closed.Key, "/release/open", map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []any{}})
	}

	rig.requireARaiseRefusesEach(t, memory, []fenceRouteWrite{
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", also: "the issue's plan task",
			before: func(t *testing.T) { activate(t, issue) }, request: takePlan},
		{route: "PUT /api/v2/issues/{key}/plans/{id}", before: landed("the take of the plan task", takePlan), request: putDefaultPlan},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", before: landed("the default task plan", putDefaultPlan), request: takeTask},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/release/close", before: landed("the take of the task", takeTask), request: closeTask},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/release/open", before: landed("the close of the release", closeTask), request: openTask},
		{route: "PUT /api/v2/issues/{key}/plans/{id}", also: "the owner's plan that cancels a task", before: func(t *testing.T) {
			landed("the open of the release", openTask)(t)
			document = uploadVersionsTo(t, rig.handler, issue, "plan.md", ":::plan_task{#implementer}\nBuild the work.\n:::\n")
		}, request: func(t *testing.T) *http.Request {
			return putPlan(t, map[string]any{"source": "owner", "artifact_id": document, "version": 1, "tasks": []any{implementer},
				"cancellations": []map[string]string{{"task": "tester", "reason": "The implementer's own checks cover the work."}}})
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
		}},
		{route: "PATCH /api/v1/issues/{key}", also: "a checked admission under an Idempotency-Key", key: admission,
			before: func(t *testing.T) { rig.handOver(t, queued, "todo") }, request: func(t *testing.T) *http.Request {
				return rig.admissionWrite(t, queued, 2, issueLastSeq(t, rig.database, queued), admission)
			}},
	})
}

// TestARefusedAdmissionLeavesNoReceiptForTheNextLeader: a keyed admission of a queued issue by
// FENCEA's daemon at FENCEA/2, held after the first check while the fence is raised to 3, answers 409
// STALE_EPOCH and leaves no request_keys row. The daemon at FENCEA/3 sends the same request under the
// same key, and it runs: it admits the issue and is not marked replayed. Sent once more, it is given
// that admission's receipt byte for byte.
func TestARefusedAdmissionLeavesNoReceiptForTheNextLeader(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue, key := rig.issues[fenceTestProject], "legion:admission:"+uuid.NewString()
	rig.handOver(t, issue, "todo")
	sequence := issueLastSeq(t, rig.database, issue)
	reached, release := rig.check.arm(t)
	deposed := rig.sent(rig.admissionWrite(t, issue, 2, sequence, key))
	testwait.Receive(t, "the deposed daemon's admission to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the admission is held", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the deposed daemon's admission", testwait.Receive(t, "the held admission", deposed),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if rows := rig.keyRows(t, key); rows != 0 {
		t.Errorf("the refused admission left %d request_keys rows, want none", rows)
	}
	admit := func(what string) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, what, rig.serve(rig.admissionWrite(t, issue, 3, sequence, key)), http.StatusOK)
	}
	granted := admit("the next leader's admission under the same key")
	if answer := decodeBody[issuePatchAnswer](t, granted); replayed(granted) || !answer.AdmissionChecked ||
		answer.Status != "in_progress" || answer.LastSeq <= sequence {
		t.Fatalf("the next leader's admission answered %s (replayed: %t), want its own run to admit %s past sequence %d",
			granted.Body.String(), replayed(granted), issue, sequence)
	}
	if again := admit("the next leader's repeat"); !replayed(again) || again.Body.String() != granted.Body.String() {
		t.Errorf("the next leader's repeat answered %s (replayed: %t), want its receipt %s", again.Body.String(), replayed(again), granted.Body.String())
	}
}

// TestAnUnkeyedAdmissionCheckStoresNothingUnderARaise: the check of an issue already in progress,
// which FENCEA's daemon sends without a key and without a status, writes nothing. Held after the first
// check at FENCEA/2 while the fence is raised to 3, it answers 200 once released, stores nothing, and
// its transaction, which only took advisory locks, is counted nowhere.
func TestAnUnkeyedAdmissionCheckStoresNothingUnderARaise(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, files: memory})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue := rig.issues[fenceTestProject]
	rig.requireARaiseRefusesEach(t, memory, []fenceRouteWrite{
		{route: "PATCH /api/v1/issues/{key}", also: "an admission check without a key", reads: true,
			before: func(t *testing.T) { rig.handOver(t, issue, "in_progress") }, request: func(t *testing.T) *http.Request {
				return rig.admissionWrite(t, issue, 2, issueLastSeq(t, rig.database, issue), "")
			}},
	})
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

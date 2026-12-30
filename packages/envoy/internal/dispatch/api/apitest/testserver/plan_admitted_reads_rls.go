//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (rig TaskWorkflowRig) PlanCustody(t *testing.T) *workflowstore.TaskSlot {
	t.Helper()
	custody := apitest.DecodeBody[api.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan's custody",
		rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil {
		t.Fatalf("%s has no plan custody", rig.Issue.Key)
	}
	return custody
}

func (rig TaskWorkflowRig) SelectPlan(t *testing.T, caller TourCaller, attempt string, tasks ...map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"source": "default", "generation": 1, "tasks": tasks}
	if attempt != "" {
		body["plan_attempt"], body["architect_session"] = attempt, "session-architect"
	}
	return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body)
}

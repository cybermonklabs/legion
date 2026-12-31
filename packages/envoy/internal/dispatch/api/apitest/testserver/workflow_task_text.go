//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type TaskTextRig struct {
	TaskWorkflowRig
	Attempt, Team, Binding string
	Bound                  TourCaller
}

func NewTaskTextRig(t *testing.T) TaskTextRig {
	t.Helper()
	rig := NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build it."})
	team := uuid.NewString()
	return TaskTextRig{TaskWorkflowRig: rig, Team: team, Attempt: rig.Take(t, "work", team), Binding: uuid.NewString(),
		Bound: rig.Worker(t, "session-0123456789abcdef")}
}

func (rig TaskTextRig) PlanID(t *testing.T) string {
	t.Helper()
	return apitest.DecodeBody[struct {
		Plan struct {
			ID string `json:"id"`
		} `json:"plan"`
	}](t, apitest.WantStatus(t, "read the selected plan", rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK)).Plan.ID
}

func (rig TaskTextRig) LaunchWith(t *testing.T, session string, given map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"team_run": rig.Team, "binding_id": rig.Binding, "readiness_revision": rig.LaunchRevision(t, rig.Attempt)}
	if session != "" {
		body["session"] = session
	}
	if given != nil {
		body["task_text"] = given
	}
	return rig.Call(t, http.MethodPut, "/runs/"+rig.Attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, body)
}

func (rig TaskTextRig) Saved(t *testing.T, what, session string, given map[string]any) report.SavedTaskText {
	t.Helper()
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, what, rig.LaunchWith(t, session, given), http.StatusOK))
	if confirmation.TaskText == nil {
		t.Fatalf("%s: the confirmation does not say whether the launch has its text", what)
	}
	return *confirmation.TaskText
}

func (rig TaskTextRig) Read(t *testing.T, caller TourCaller) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPost, "/runs/"+rig.Attempt+"/launches/1/task-text", caller, nil)
}

func (rig TaskTextRig) Eligibility(t *testing.T) report.TaskLaunchEligibility {
	t.Helper()
	request := rig.RequestFor(t, http.MethodGet, "/runs/"+rig.Attempt+"/launches/1?task=work", rig.Daemon, nil)
	request.Header.Set("X-Dispatch-Task-Session", rig.Bound.Token)
	request.Header.Set("X-Dispatch-Task-Team", rig.Team)
	request.Header.Set("X-Dispatch-Task-Binding", rig.Binding)
	return apitest.DecodeBody[report.TaskLaunchEligibility](t, apitest.WantStatus(t, "check the launch as its daemon", rig.Serve(request), http.StatusOK))
}

func (rig TaskTextRig) SavedRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_launch_task_texts where issue_key = $1`, rig.Issue.Key).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

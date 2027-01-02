package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestRegisterTaskPlanRelaysTheExactAuthoredCancellation(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const planID = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const reason = "Retire the duplicate check. Keep its previous report."
	type cancellation struct {
		Task   string `json:"task"`
		Reason string `json:"reason"`
	}
	var mu sync.Mutex
	var received []cancellation
	var recorded *cancellation
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/internal/issues/"+issue+"/workflow":
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true,
				Plan: &dispatch.WorkflowPlan{ID: planID, Generation: 1, Group: "owner"}})
		case r.Method == http.MethodPut && r.URL.Path == "/api/internal/issues/"+issue+"/plan":
			var got struct {
				ID            string                  `json:"id"`
				ArtifactID    string                  `json:"artifact_id"`
				Version       int                     `json:"version"`
				Tasks         []dispatch.WorkflowTask `json:"tasks"`
				Cancellations []cancellation          `json:"cancellations"`
			}
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if got.ID != planID {
				t.Errorf("the relay names plan %q, want %q", got.ID, planID)
			}
			mu.Lock()
			defer mu.Unlock()
			received = append(received, got.Cancellations...)
			refuse := func(message string) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(Failure{Code: "PLAN_INPUT", Error: message})
			}
			if len(got.Cancellations) != 1 {
				refuse("the writer received no cancellation for the removed task")
				return
			}
			request := got.Cancellations[0]
			if request.Task != "drop" {
				refuse("cancellations name task " + request.Task + ", which this plan version does not remove")
				return
			}
			if recorded != nil && *recorded != request {
				refuse("this plan version already recorded a different cancellation write")
				return
			}
			recorded = &request
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: planID, Generation: 1, Group: "owner",
				ArtifactID: &got.ArtifactID, Version: &got.Version, Tasks: got.Tasks})
		default:
			t.Errorf("unexpected Dispatch route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport)
	h, _, documents := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Dispatch = taskPlanRelayFixture{Client: opts.Dispatch, TaskPlanClient: client}
	})
	seedTree(t, h, issue)
	documents.documents = map[string]string{planDoc: issue}
	documents.approvals = map[string]dispatch.Approval{planDoc: {LatestVersion: 2}}
	documents.plans = map[string]dispatch.DocumentVersion{}
	documents.givePlan(planDoc, 2, dispatch.DocumentBlock{ID: "keep", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc",
		Type: plan.TaskBlockType, Text: "Keep this work.", Attributes: map[string]string{"role": "implementer"}})
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	put := func(task, why string) *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
			"grantId": grant, "issue": issue, "artifactId": planDoc, "version": 2,
			"cancellations": []cancellation{{Task: task, Reason: why}},
		}, nil)
	}
	first := put("drop", reason)
	if first.Code != http.StatusOK {
		t.Fatalf("register with the authored cancellation: HTTP %d %s", first.Code, first.Body)
	}
	if replay := put("drop", reason); replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay the exact cancellation: HTTP %d %s, want %s", replay.Code, replay.Body, first.Body)
	}
	for _, tc := range []struct{ task, reason, message string }{
		{"unknown-task", reason, "cancellations name task unknown-task"},
		{"drop", "Different reason", "already recorded a different cancellation write"},
	} {
		answer := put(tc.task, tc.reason)
		if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), tc.message) {
			t.Fatalf("refused cancellation returned %d %s, want %q", answer.Code, answer.Body, tc.message)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if recorded == nil || *recorded != (cancellation{Task: "drop", Reason: reason}) || len(received) != 4 || received[0] != received[1] {
		t.Fatalf("Dispatch received %+v and holds %+v, want the exact original and its replay", received, recorded)
	}
}

func TestPlanRegistrationCancellationRequestGolden(t *testing.T) {
	t.Parallel()
	golden(t, "plan-register-cancellations-request.json", PlanRegisterRequest{
		GrantID: "grant-208", Issue: "LEGION-208", ArtifactID: planDoc, Version: 2,
		Cancellations: []report.PlanTaskCancellation{
			{Task: "drop", Reason: "Retire the duplicate check. Keep its previous report."},
		},
	})
}

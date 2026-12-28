package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+issue+"/workflow":
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true,
				Plan: &dispatch.WorkflowPlan{ID: planID, Generation: 1, Group: "owner"}})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v2/issues/"+issue+"/plans/"+planID:
			var got struct {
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
	h, _, _ := newArchitectHarnessWith(t, nil, nil, func(opts *Options) {
		opts.Dispatch = taskPlanRelayFixture{Client: opts.Dispatch, TaskPlanClient: client}
	})
	seedTree(t, h, issue)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	put := func(task, why string) *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
			"grantId": grant, "issue": issue, "artifactId": planDoc, "version": 2,
			"tasks":         []PlanTaskRequest{{ID: "keep", Role: "implementer", Needs: []string{}}},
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
		{"unknown-task", reason, "cancellations name task unknown-task, which this plan version does not remove"},
		{"drop", "Different reason", "this plan version already recorded a different cancellation write"},
	} {
		answer := put(tc.task, tc.reason)
		requireTaskPlanRefusal(t, answer, tc.message)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []cancellation{{Task: "drop", Reason: reason}, {Task: "drop", Reason: reason},
		{Task: "unknown-task", Reason: reason}, {Task: "drop", Reason: "Different reason"}}
	if recorded == nil || *recorded != want[0] || !slices.Equal(received, want) {
		t.Fatalf("Dispatch received %+v and holds %+v, want writes %+v and the original cancellation", received, recorded, want)
	}
}

func TestPlanRegistrationCancellationRequestGolden(t *testing.T) {
	t.Parallel()
	golden(t, "plan-register-cancellations-request.json", PlanRegisterRequest{
		GrantID: "grant-208", Issue: "LEGION-208", ArtifactID: planDoc, Version: 2,
		Tasks: []PlanTaskRequest{{ID: "keep", Role: "implementer", Needs: []string{}}},
		Cancellations: []dispatch.PlanTaskCancellation{
			{Task: "drop", Reason: "Retire the duplicate check. Keep its previous report."},
		},
	})
}

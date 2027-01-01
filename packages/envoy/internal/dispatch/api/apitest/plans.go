//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func At(n int) time.Time { return StepStart.Add(time.Duration(n) * time.Minute) }

var DefaultStepLine = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}

func DefaultPlanBody(actor map[string]any, generation int) map[string]any {
	return map[string]any{
		"actor": actor, "generation": generation, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": DefaultStepLine}},
	}
}

func PutPlanRecord(t *testing.T, handler http.Handler, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return SessionRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/plans/"+id, body)
}

func PutPlanRecordOK(t *testing.T, handler http.Handler, issue, id string, body any) model.PlanRecord {
	t.Helper()
	response := PutPlanRecord(t, handler, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write plan %s of %s: status=%d body=%s, want 200", id, issue, response.Code, response.Body.String())
	}
	return DecodeBody[model.PlanRecord](t, response)
}

func RetroIdentity(actor map[string]any, generation int) map[string]any {
	return map[string]any{
		"actor": actor, "task": "default", "step": 0, "kind": "retro", "role": "implementer", "generation": generation,
	}
}

func PutRating(t *testing.T, handler http.Handler, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return SessionRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id+"/rating", body)
}

func PutRatingOK(t *testing.T, handler http.Handler, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := PutRating(t, handler, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("rate retro %s of %s: status=%d body=%s, want 200", id, issue, response.Code, response.Body.String())
	}
	return DecodeBody[model.StepRecord](t, response)
}

func ReadPlans(t *testing.T, handler http.Handler, project, query string) model.ProjectPlans {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/plans"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the plans of %s: status=%d body=%s, want 200", project, response.Code, response.Body.String())
	}
	return DecodeBody[model.ProjectPlans](t, response)
}

type Run struct {
	Kind, Role     string
	Place          int
	Started, Ended *time.Time
	Result         string
}

func RecordRuns(t *testing.T, handler http.Handler, project, issue string, runs ...Run) []string {
	t.Helper()
	ids := make([]string, len(runs))
	for index, each := range runs {
		ids[index] = uuid.NewString()
		body := map[string]any{
			"actor": DaemonSessionOf(project), "task": "default", "step": each.Place, "kind": each.Kind,
			"role": each.Role, "generation": 1,
		}
		if each.Started != nil {
			PutStepOK(t, handler, issue, ids[index], WithFields(body, map[string]any{"started_at": *each.Started}))
		}
		if each.Ended != nil {
			end := WithFields(body, map[string]any{"result": each.Result, "ended_at": *each.Ended})
			if each.Result == "failed" {
				end["returned_to"] = 2
			}
			PutStepOK(t, handler, issue, ids[index], end)
		}
	}
	return ids
}

func HoldsPlan(t *testing.T, handler http.Handler, issue string) bool {
	t.Helper()
	CloseIssue(t, handler, issue)
	project, _, _ := strings.Cut(issue, "-")
	read := ReadPlans(t, handler, project, "")
	for _, finished := range read.Issues {
		if finished.Issue == issue {
			return finished.Plan != nil
		}
	}
	t.Fatalf("the read of %s's plans does not list %s, which was just closed: %s", project, issue, AsJSON(t, read.Issues))
	return false
}

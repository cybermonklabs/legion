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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

func SeedFinishedAttempt(t *testing.T, database *store.Store, issue, plan, run, key, role, kind, verdict, check string, start, end int, rating *int, reason *string) {
	t.Helper()
	SeedExec(t, database, "create native task slot", `
		insert into workflow_task_slots (issue_key, task_key, task_id)
		values ($1, $2, $2)`, issue, key)
	SeedExec(t, database, "record native attempt", `
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at, fix_check)
		values ($1, $2::uuid, $3, $3, gen_random_uuid(), 'LEG', $4, 0, jsonb_build_object('id', $3::text, 'role', $5::text), $6, nullif($7, ''))`,
		issue, run, key, plan, role, At(start), check)
	SeedExec(t, database, "record native launch", `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
		values ($1, $2::uuid, 1, $3, $4, $5, 1, $6, gen_random_uuid(), $7)`,
		issue, run, key, kind, map[string]int{"step": 1, "retro": 0}[kind], "fixture-session-"+run, At(end))
	SeedExec(t, database, "record accepted native report", `
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, rating, rating_reason)
		values ($1, $2::uuid, 1, 'Fixture result.', $3, '', '{}', $3, $4, $5)`, issue, run, verdict, rating, reason)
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

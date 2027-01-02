//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() { addTourSteps("steps", stepsTourSteps) }

func stepsTourSteps() []TourStep {
	issueMissing := TourMissing{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/step-tasks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.WriteTwoTasks(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: TourPerson("alice")}
			},
			Missing: []TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/runs", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.WriteTwoTasks(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: TourPerson("alice")}
			},
			Missing: []TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/steps", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.WriteStep(t, issue, uuid.NewString(), apitest.TourStepStart())
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: TourPerson("alice")}
			},
			Missing: []TourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourStepStart())
				return StepWriteOf(issue, run, apitest.TourStepEnd())
			},
			Missing: []TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourRetroStart())
				return StepWriteOf(issue, run, apitest.TourRating())
			},
			Missing: []TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/experiment", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourStepStart())
				return StepWriteOf(issue, run, apitest.TourExperiment())
			},
			Missing: []TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				run := uuid.NewString()
				tour.WriteStep(t, issue, run, apitest.TourStepStart())
				return StepWriteOf(issue, run, apitest.TourCommits())
			},
			Missing: []TourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return StepWriteOf(tour.Issue(t), uuid.NewString(), apitest.TourDefaultPlan())
			},
			Missing: []TourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/claim-plan", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue, holder := ClaimedPlanTourIssue(t, tour, "")
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: holder, Body: TourClaimPlanBody()}
			},
			Missing: []TourMissing{issueMissing}, RefusesUndeclared: true, UndeclaredCode: apicode.PlanInput,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/claim-steps/{task}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue, holder := ClaimedStepTourIssue(t, tour, "")
				return TourRequest{Path: map[string]string{"key": issue.Key, "task": "prepare"}, As: holder,
					Body: map[string]string{"action": "start"}}
			},
			Missing: []TourMissing{issueMissing}, RefusesUndeclared: true, UndeclaredCode: apicode.PlanInput,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/plans", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.WritePlan(t, issue, uuid.NewString(), apitest.TourDefaultPlan())
				apitest.CloseIssue(t, tour.Handler, issue.Key)
				return TourRequest{Path: map[string]string{"key": tour.ProjectOf(t, issue)}, As: TourPerson("alice")}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return attestationWriteOf(tour.Issue(t))
			},
			Missing: []TourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := attestationWriteOf(tour.Issue(t))
				request.Path["owner"], request.Path["repo"], request.Path["number"] = "acme", "widgets", "12"
				return request
			},
			Missing: []TourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				route := tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"})
				if written := tour.Send(t, route, attestationWriteOf(issue), ""); written.Code != http.StatusOK {
					t.Fatalf("write an attestation of %s: %d %s", issue.Key, written.Code, written.Body.String())
				}
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: TourPerson("alice")}
			},
			Missing: []TourMissing{issueMissing},
		},
	}
}

func ClaimedPlanTourIssue(t *testing.T, tour *RouteTour, session string) (apitest.TourIssue, TourCaller) {
	t.Helper()
	rig := TaskWorkflowRig{RouteTour: tour, Issue: tour.Issue(t)}
	caller := NewBrokerCaller(t)
	token := "claim-plan-tour-" + rig.Issue.Key
	if session == "" {
		session = token
	}
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session = session
	tour.BrokerSays(token, answer)
	holder := TourCaller{Token: token, Broker: caller}
	apitest.WantStatus(t, "take the claim",
		rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	return rig.Issue, holder
}

func ClaimedStepTourIssue(t *testing.T, tour *RouteTour, session string) (apitest.TourIssue, TourCaller) {
	t.Helper()
	issue, holder := ClaimedPlanTourIssue(t, tour, session)
	rig := TaskWorkflowRig{RouteTour: tour, Issue: issue}
	body := TourClaimPlanBody()
	body["tasks"] = []map[string]any{{"id": "prepare"}}
	apitest.WantStatus(t, "write a claim plan with an implicit step",
		rig.Call(t, http.MethodPut, "/claim-plan", holder, body), http.StatusOK)
	return issue, holder
}

func TourClaimPlanBody() map[string]any {
	return map[string]any{
		"id": uuid.NewString(), "previous_version": 0, "version": 1,
		"tasks": []map[string]any{{"id": "prepare", "steps": []string{"tester"}}},
	}
}

func attestationWriteOf(issue apitest.TourIssue) TourRequest {
	return TourRequest{
		Path: map[string]string{"key": issue.Key, "generation": "1", "task": "default", "attester": "default", "place": "3"},
		Body: map[string]any{
			"actor": map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
			"step":  uuid.NewString(), "entry": 1, "attempt": 0, "source_head": apitest.HeadX, "read_head": apitest.HeadX, "verdict": "pass",
		},
		As: TourBearer("agent-token"),
	}
}

func (tour *RouteTour) WriteTwoTasks(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	tour.WritePlan(t, issue, uuid.NewString(), apitest.TourTwoTaskPlan(issue.Document))
	run := uuid.NewString()
	tour.WriteStep(t, issue, run, apitest.TourTaskStart("a", 1))
	return run
}

func (tour *RouteTour) AnsweredWhileTheRowIsHeld(t *testing.T, kind, id string, sending *http.Request, name string) *httptest.ResponseRecorder {
	t.Helper()
	handler, pid := OneConnectionHandler(t, (*api.ServerDepsForTest(tour.Served)))
	holding, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the %s row %s: %v", kind, id, err)
	}
	defer func() {
		if err := holding.Rollback(t.Context()); err != nil {
			t.Errorf("release the %s row %s: %v", kind, id, err)
		}
	}()
	if _, err := holding.Exec(t.Context(), `select id from workflow_nodes where kind = $1 and id = $2 for update`, kind, id); err != nil {
		t.Fatalf("lock the %s row %s: %v", kind, id, err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sending)
		answered <- response
	}()
	response, early := storetest.WaitForQueuedBehind(t, holding, pid, answered)
	if !early {
		t.Fatalf("%s waited on the lock of the record's row: it wrote, where an equal write writes nothing", name)
	}
	return response
}

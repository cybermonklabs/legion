//go:build testhooks

package testserver

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("internal", internalTourSteps) }

type internalTourCase struct {
	old, internal, name, pick string
	status                    int
	move                      func(*testing.T, *RouteTour, *TourRequest)
}

func internalTourSteps() []TourStep {
	const run = "/issues/{key}/runs/{run}"
	const attestation = "attestations/{generation}/{task}/{attester}/{place}"
	cases := []internalTourCase{
		{old: "PUT /issues/{key}/plans/{id}", internal: "PUT /issues/{key}/plan", pick: "plan", move: pathToBody("id", "id")},
		{old: "PUT /issues/{key}/" + attestation, internal: "PUT /issues/{key}/" + attestation, name: "of a task", pick: "task"},
		{old: "PUT /issues/{key}/pull-request-" + attestation + "/{owner}/{repo}/{number}", internal: "PUT /issues/{key}/" + attestation, name: "of a pull request", pick: "pull_request",
			move: func(_ *testing.T, _ *RouteTour, request *TourRequest) {
				request.Query = url.Values{"repository": {request.Path["owner"] + "/" + request.Path["repo"]}, "pull_request": {request.Path["number"]}}
			}},
		{old: "POST /issues/{key}/tasks/{task}/release/close", internal: "POST /issues/{key}/tasks/{task}/release", name: "closed", pick: "closed", move: bodyState("closed")},
		{old: "POST /issues/{key}/tasks/{task}/release/open", internal: "POST /issues/{key}/tasks/{task}/release", name: "open", pick: "open", move: bodyState("open")},
		{old: "PUT " + run + "/launches/{number}", internal: "PUT " + run + "/launches/{number}", name: "binding", pick: "binding"},
		{old: "PUT " + run + "/launches/{number}/execution", internal: "PUT " + run + "/launches/{number}", name: "execution model", pick: "execution_model"},
		{old: "DELETE " + run + "/launches/{number}", internal: "POST " + run + "/launches/{number}/end", name: "retired", pick: "retirement", move: bodyState("retired")},
		{old: "PUT " + run + "/report-applications/{receipt}", internal: "POST " + run + "/reports/{receipt}/settle", name: "applied", pick: "applied", move: bodyState("applied")},
		{old: "PUT " + run + "/report-returns/{receipt}", internal: "POST " + run + "/reports/{receipt}/settle", name: "returned", pick: "returned", move: bodyState("returned")},
		{old: "PUT /issues/{key}/workflow/waits/{id}", internal: "PUT /issues/{key}/waits/{id}", name: "declared", pick: "declared"},
		{old: "PUT /issues/{key}/workflow/waits/{id}/acknowledgement", internal: "PUT /issues/{key}/waits/{id}", name: "ended", pick: "ended", move: bodyState("ended")},
		{old: "GET /projects/{key}/outside-task-grants", internal: "GET /projects/{key}/work", name: "held tasks", pick: "held_tasks", move: query("include", "held_tasks")},
		{old: "GET /legion/admission-blocks", internal: "GET /projects/{key}/work", name: "admission block", pick: "admission_block",
			move: func(t *testing.T, tour *RouteTour, request *TourRequest) {
				request.Path = map[string]string{"key": tour.Project(t)}
				query("include", "admission_block")(t, tour, request)
			}},
		{old: "GET /access/person", internal: "GET /access", name: "a person", pick: "person"},
		{old: "GET /projects/{key}/membership", internal: "GET /access", name: "a project", pick: "membership", move: pathToQuery("key", "project")},
		{old: "GET /access/projects/{key}/repositories", internal: "GET /access", name: "its repositories", pick: "repositories",
			move: func(t *testing.T, tour *RouteTour, request *TourRequest) {
				pathToQuery("key", "project")(t, tour, request)
				query("include", "repositories")(t, tour, request)
			}},
	}
	for state, old := range map[string]string{"reserved": "", "assigned": "/assign", "consumed": "/consume"} {
		cases = append(cases, internalTourCase{old: "POST /session-moves" + old, internal: "PUT /session-moves/{session_id}", name: state, pick: state, status: http.StatusOK,
			move: func(t *testing.T, tour *RouteTour, request *TourRequest) {
				bodyState(state)(t, tour, request)
				body := request.Body.(map[string]any)
				if session, named := body["session_id"].(string); named {
					request.Path = map[string]string{"session_id": session}
					delete(body, "session_id")
				}
			}})
	}
	for kind, old := range map[string]string{"groups": "merge-bot/groups", "journal": "merge-bot/journal", "shadow": "merge-bot/shadow", "staging": "merge-bot/staging",
		"decisions": "merge-window/decisions", "labels": "merge-window/labels", "design_gate_changes": "design-gate-changes", "workflow_changes": "workflow-changes"} {
		cases = append(cases, internalTourCase{old: "GET /" + old, internal: "GET /merges", name: kind, pick: kind, move: query("kind", kind)})
	}

	var steps []TourStep
	for _, group := range slices.Sorted(maps.Keys(tourRegistry.groups)) {
		if group == "internal" {
			continue
		}
		for _, step := range tourRegistry.groups[group].steps() {
			for _, moved := range cases {
				if !step.Internal && step.Setup != nil && moved.old == step.Method+" "+step.Pattern {
					steps = append(steps, moved.step(step))
				}
			}
		}
	}
	return steps
}

func (moved internalTourCase) step(step TourStep) TourStep {
	setup := step.Setup
	step.Internal = true
	step.Method, step.Pattern, _ = strings.Cut(moved.internal, " ")
	step.Case = moved.pick
	step.Name = strings.Trim(moved.name+", "+step.Name, ", ")
	if moved.status != 0 {
		step.Status = moved.status
	}
	step.Missing = slices.DeleteFunc(slices.Clone(step.Missing), func(missing TourMissing) bool { return !strings.Contains(step.Pattern, "{"+missing.Param+"}") })
	step.Setup = func(t *testing.T, tour *RouteTour) TourRequest {
		request := setup(t, tour)
		if moved.move != nil {
			moved.move(t, tour, &request)
		}
		return request
	}
	return step
}

func bodyState(state string) func(*testing.T, *RouteTour, *TourRequest) {
	return func(t *testing.T, _ *RouteTour, request *TourRequest) { bodyMembers(t, request)["state"] = state }
}

func pathToBody(name, member string) func(*testing.T, *RouteTour, *TourRequest) {
	return func(t *testing.T, _ *RouteTour, request *TourRequest) {
		bodyMembers(t, request)[member] = request.Path[name]
	}
}

func query(name, value string) func(*testing.T, *RouteTour, *TourRequest) {
	return func(_ *testing.T, _ *RouteTour, request *TourRequest) {
		request.Query = maps.Clone(request.Query)
		if request.Query == nil {
			request.Query = url.Values{}
		}
		request.Query.Set(name, value)
	}
}

func pathToQuery(name, key string) func(*testing.T, *RouteTour, *TourRequest) {
	return func(t *testing.T, tour *RouteTour, request *TourRequest) {
		query(key, request.Path[name])(t, tour, request)
	}
}

func bodyMembers(t *testing.T, request *TourRequest) map[string]any {
	t.Helper()
	body := map[string]any{}
	if request.Body != nil {
		if err := json.Unmarshal(apitest.MustEncode(t, request.Body), &body); err != nil {
			t.Fatalf("the body of %+v is no object: %v", request.Body, err)
		}
	}
	request.Body = body
	return body
}

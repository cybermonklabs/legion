//go:build testhooks

package testserver

import (
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func init() { addTourSteps("internal", internalTourSteps) }

type internalTourCase struct {
	old, internal, name, pick string
	move                      func(*testing.T, *RouteTour, *TourRequest)
}

func internalTourSteps() []TourStep {
	cases := []internalTourCase{
		{old: "GET /projects/{key}/outside-task-grants", internal: "GET /projects/{key}/work", name: "held tasks", pick: "held_tasks", move: query("include", "held_tasks")},
		{old: "GET /legion/admission-blocks", internal: "GET /projects/{key}/work", name: "admission block", pick: "admission_block",
			move: func(t *testing.T, tour *RouteTour, request *TourRequest) {
				request.Path = map[string]string{"key": tour.Project(t)}
				query("include", "admission_block")(t, tour, request)
			}},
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
	step.Missing = slices.DeleteFunc(slices.Clone(step.Missing), func(missing TourMissing) bool { return !strings.Contains(step.Pattern, "{"+missing.Param+"}") })
	step.Setup = func(t *testing.T, tour *RouteTour) TourRequest {
		request := setup(t, tour)
		moved.move(t, tour, &request)
		return request
	}
	return step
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

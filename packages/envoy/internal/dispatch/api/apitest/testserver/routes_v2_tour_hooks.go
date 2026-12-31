//go:build testhooks

package testserver

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func (step TourStep) SetupMethod(t *testing.T, tour *RouteTour) (*RouteTour, TourRequest) {
	t.Helper()
	if step.SetupIsolated != nil {
		return step.SetupIsolated(t)
	}
	return tour, step.Setup(t, tour)
}

var tourGroups = map[string]func() []TourStep{}

func addTourSteps(group string, steps func() []TourStep) {
	if _, added := tourGroups[group]; added {
		panic("the route tour's group " + group + " is added twice")
	}
	tourGroups[group] = steps
}

func (step TourStep) Route() string {
	return step.Method + " /api/v2" + step.Pattern
}

func (step TourStep) NameMethod() string {
	if step.Name == "" {
		return step.Route()
	}
	return step.Route() + ": " + step.Name
}

func TourSteps() []TourStep {
	var steps []TourStep
	for _, group := range slices.Sorted(maps.Keys(tourGroups)) {
		steps = append(steps, tourGroups[group]()...)
	}
	slices.SortStableFunc(steps, func(left, right TourStep) int { return strings.Compare(left.NameMethod(), right.NameMethod()) })
	return steps
}

// SendTourSteps sends, on tour, each step of the route tour that names names, in that order: its
// own setup, then its request, which must answer the step's status. A step's setup calls it to make
// on its own what the named steps write, as alice's other steps would in the walk.
func (tour *RouteTour) SendTourSteps(t *testing.T, names ...string) {
	t.Helper()
	steps := TourSteps()
	for _, name := range names {
		at := slices.IndexFunc(steps, func(step TourStep) bool { return step.NameMethod() == name })
		if at < 0 {
			t.Fatalf("the route tour has no step %s", name)
		}
		step := steps[at]
		if step.SetupIsolated != nil {
			t.Fatalf("the step %s sets up a tour of its own, so it writes nothing on this one", name)
		}
		if answer := tour.Send(t, tour.StepRoute(t, step), step.Setup(t, tour), ""); answer.Code != step.Status {
			t.Fatalf("the step %s answered %d %s, want %d", name, answer.Code, answer.Body.String(), step.Status)
		}
	}
}

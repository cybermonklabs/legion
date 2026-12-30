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

// AddTourSteps registers a route group in the HTTP API tour.
func AddTourSteps(group string, steps func() []TourStep) {
	addTourSteps(group, steps)
}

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

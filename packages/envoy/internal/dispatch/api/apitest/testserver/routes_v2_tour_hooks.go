//go:build testhooks

package testserver

import (
	"maps"
	"path/filepath"
	"runtime"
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

type tourGroup struct {
	file  string
	steps func() []TourStep
}

// TourRegistry is a list of steps by the groups that add them. The tour's own is filled while the
// program starts and is read by tests that run in parallel, so a test that adds a group fills another.
type TourRegistry struct{ groups map[string]tourGroup }

var tourRegistry TourRegistry

func (registry *TourRegistry) add(group, file string, steps func() []TourStep) {
	if _, added := registry.groups[group]; added {
		panic("the route tour's group " + group + " is added twice")
	}
	if registry.groups == nil {
		registry.groups = map[string]tourGroup{}
	}
	registry.groups[group] = tourGroup{file: filepath.Base(file), steps: steps}
}

func (registry *TourRegistry) AddTourSteps(group string, steps func() []TourStep) {
	_, file, _, _ := runtime.Caller(1)
	registry.add(group, file, steps)
}

// AddTourSteps adds a group of steps to the tour, from a file's init. It is exported for a file that
// is no part of this package: the --steps file of cmd/dispatch-side-by-side, which that command lays
// over package routes_test to send a build steps that its own tour does not hold.
func AddTourSteps(group string, steps func() []TourStep) {
	_, file, _, _ := runtime.Caller(1)
	tourRegistry.add(group, file, steps)
}

func comparedAlone(steps func() []TourStep) func() []TourStep {
	return func() []TourStep {
		compared := steps()
		for k := range compared {
			compared[k].Compared = true
		}
		return compared
	}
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

// hook is whether the step sends its request to a test hook, which is no route of the tour: the
// side-by-side run alone sends it (sideBySideSteps).
func (step TourStep) Hook() bool { return strings.HasPrefix(step.Pattern, "/_test/") }

func TourSteps() []TourStep {
	return slices.DeleteFunc(WrittenSteps(), func(step TourStep) bool { return step.Hook() || step.Compared })
}

func WrittenSteps() []TourStep { return tourRegistry.Steps() }

func (registry *TourRegistry) Steps() []TourStep {
	var steps []TourStep
	for _, group := range slices.Sorted(maps.Keys(registry.groups)) {
		for _, step := range registry.groups[group].steps() {
			step.File = registry.groups[group].file
			steps = append(steps, step)
		}
	}
	slices.SortStableFunc(steps, func(left, right TourStep) int { return strings.Compare(left.NameMethod(), right.NameMethod()) })
	return steps
}

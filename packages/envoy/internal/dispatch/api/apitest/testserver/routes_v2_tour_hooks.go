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

var tourGroups = map[string]tourGroup{}

func addTourSteps(group string, steps func() []TourStep) {
	if _, added := tourGroups[group]; added {
		panic("the route tour's group " + group + " is added twice")
	}
	_, file, _, _ := runtime.Caller(1)
	tourGroups[group] = tourGroup{file: filepath.Base(file), steps: steps}
}

// comparedAlone marks steps as the side-by-side run's alone. They send one route again and again, each
// time in another state, to ask how two servers differ there: the tour holds the route to its rules by
// other steps, and some of these are refused, which its rules on repeats do not provide for.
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

func WrittenSteps() []TourStep {
	var steps []TourStep
	for _, group := range slices.Sorted(maps.Keys(tourGroups)) {
		for _, step := range tourGroups[group].steps() {
			step.File = tourGroups[group].file
			steps = append(steps, step)
		}
	}
	slices.SortStableFunc(steps, func(left, right TourStep) int { return strings.Compare(left.NameMethod(), right.NameMethod()) })
	return steps
}

//go:build testhooks

package routetour

import (
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type tourGroup struct {
	file    string
	steps   func() []testserver.TourStep
	outside bool
}

// TourRegistry is a list of steps by the groups that add them. The tour's own is filled while the
// program starts and is read by tests that run in parallel, so a test that adds a group fills another.
type TourRegistry struct{ groups map[string]tourGroup }

var tourRegistry TourRegistry

// CopyTourRegistry answers a registry that holds the tour's groups, for a test that adds one beside them.
func CopyTourRegistry() *TourRegistry {
	return &TourRegistry{groups: maps.Clone(tourRegistry.groups)}
}

func (registry *TourRegistry) add(name string, group tourGroup) {
	if _, added := registry.groups[name]; added {
		panic("the route tour's group " + name + " is added twice")
	}
	if registry.groups == nil {
		registry.groups = map[string]tourGroup{}
	}
	group.file = filepath.Base(group.file)
	registry.groups[name] = group
}

// AddTourSteps adds a group of steps to the registry, as the function AddTourSteps adds one to the tour.
func (registry *TourRegistry) AddTourSteps(group string, steps func() []testserver.TourStep) {
	_, file, _, _ := runtime.Caller(1)
	registry.add(group, tourGroup{file: file, steps: comparedAlone(steps), outside: true})
}

// AddTourSteps adds a group of steps to the tour, from a file's init. It is exported for a file that
// is no part of this package: the --steps file of cmd/dispatch-side-by-side, which that command lays
// over package routes_test to send a build steps that its own tour does not hold. Each such step is sent
// for itself alone: the requests of the other callers are made from this package's steps, with it or
// without it.
func AddTourSteps(group string, steps func() []testserver.TourStep) {
	_, file, _, _ := runtime.Caller(1)
	tourRegistry.add(group, tourGroup{file: file, steps: comparedAlone(steps), outside: true})
}

func addTourSteps(group string, steps func() []testserver.TourStep) {
	_, file, _, _ := runtime.Caller(1)
	tourRegistry.add(group, tourGroup{file: file, steps: steps})
}

func comparedAlone(steps func() []testserver.TourStep) func() []testserver.TourStep {
	return func() []testserver.TourStep {
		compared := steps()
		for k := range compared {
			compared[k].Compared = true
		}
		return compared
	}
}

func TourSteps() []testserver.TourStep { return tourRegistry.TourSteps() }

// TourSteps answers the steps that the route tour's tests and the callers' requests are made from.
func (registry *TourRegistry) TourSteps() []testserver.TourStep {
	return slices.DeleteFunc(registry.Steps(), func(step testserver.TourStep) bool { return step.Hook() || step.Compared })
}

func WrittenSteps() []testserver.TourStep { return tourRegistry.Steps() }

// Steps answers every step in the order of its name, the steps added from outside this package after all
// others: a reader that takes a route's first step takes the same one with a steps file as without.
func (registry *TourRegistry) Steps() []testserver.TourStep {
	var own, outside []testserver.TourStep
	for _, name := range slices.Sorted(maps.Keys(registry.groups)) {
		group := registry.groups[name]
		for _, step := range group.steps() {
			step.File, step.Outside = group.file, group.outside
			if step.Outside {
				outside = append(outside, step)
			} else {
				own = append(own, step)
			}
		}
	}
	byName := func(left, right testserver.TourStep) int {
		return strings.Compare(left.NameMethod(), right.NameMethod())
	}
	slices.SortStableFunc(own, byName)
	slices.SortStableFunc(outside, byName)
	return append(own, outside...)
}

//go:build testhooks

package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var plantedIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)

func testRouteHooks(env settingValues, problems *settingProblems) core.TestRouteHooks {
	var hooks core.TestRouteHooks
	read := func(name string) (route, value string, ok bool) {
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return "", "", false
		}
		route, value, err := core.ParseTestRouteHook(raw)
		if err != nil {
			problems.invalid(name, fmt.Errorf("%s: %w", name, err))
			return "", "", false
		}
		return route, value, true
	}
	if route, value, ok := read("DISPATCH_TEST_ROUTE_DELAY"); ok {
		if delay, err := time.ParseDuration(value); err != nil || delay <= 0 {
			problems.invalid("DISPATCH_TEST_ROUTE_DELAY", fmt.Errorf("DISPATCH_TEST_ROUTE_DELAY: %q is not a positive Go duration", value))
		} else {
			hooks.DelayRoute, hooks.Delay = route, delay
		}
	}
	if route, value, ok := read("DISPATCH_TEST_PLANT_ITEM"); ok {
		if !plantedIssueKey.MatchString(value) {
			problems.invalid("DISPATCH_TEST_PLANT_ITEM", fmt.Errorf("DISPATCH_TEST_PLANT_ITEM: %q is not an issue key", value))
		} else {
			hooks.PlantRoute, hooks.PlantIssue = route, value
		}
	}
	return hooks
}

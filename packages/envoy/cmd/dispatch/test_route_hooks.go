//go:build testhooks

package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	routeDelaySetting = "DISPATCH_TEST_ROUTE_DELAY"
	plantItemSetting  = "DISPATCH_TEST_PLANT_ITEM"
)

var plantedIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)

func testRouteDelay(env settingValues, hooks *core.TestRouteHooks) error {
	route, value, err := testRouteHook(env, routeDelaySetting)
	if err != nil || route == "" {
		return err
	}
	delay, err := time.ParseDuration(value)
	if err != nil || delay <= 0 {
		return fmt.Errorf("%s: %q is not a positive Go duration", routeDelaySetting, value)
	}
	hooks.DelayRoute, hooks.Delay = route, delay
	return nil
}

func testPlantItem(env settingValues, hooks *core.TestRouteHooks) error {
	route, value, err := testRouteHook(env, plantItemSetting)
	if err != nil || route == "" {
		return err
	}
	if !plantedIssueKey.MatchString(value) {
		return fmt.Errorf("%s: %q is not an issue key", plantItemSetting, value)
	}
	hooks.PlantRoute, hooks.PlantIssue = route, value
	return nil
}

// testRouteHook reads `<METHOD> <pattern>=<value>`. It does not know the route table: the server
// refuses a route the table does not mount when it mounts the table.
func testRouteHook(env settingValues, name string) (route, value string, err error) {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return "", "", nil
	}
	route, value, cut := strings.Cut(raw, "=")
	method, pattern, spaced := strings.Cut(strings.TrimSpace(route), " ")
	pattern, value = strings.TrimSpace(pattern), strings.TrimSpace(value)
	if !cut || !spaced || method == "" || pattern == "" || value == "" {
		return "", "", fmt.Errorf("%s: %q is not <METHOD> <pattern>=<value>", name, raw)
	}
	return method + " " + pattern, value, nil
}

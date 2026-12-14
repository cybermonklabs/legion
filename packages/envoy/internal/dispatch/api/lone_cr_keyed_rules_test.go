package api

import (
	"maps"
	"slices"
	"testing"
)

func TestEveryKeyedInventoryRouteHasALoneCRRule(t *testing.T) {
	t.Parallel()
	inventory := readIdentifierInventory(t)
	mounted := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	for _, entry := range inventory.Entries {
		if entry.Class != "refuses" || !entry.Keyed {
			continue
		}
		name := entry.Method + " " + entry.Pattern
		route, ok := mounted[name]
		if !ok {
			t.Errorf("%s: route is not mounted", entry.named())
			continue
		}
		if route.LoneCRs == nil {
			t.Errorf("%s: keyed refusal route has no LoneCRs pre-claim rule", entry.named())
		}
	}
}

func TestEveryLoneCRRuleNamesAMountedRoute(t *testing.T) {
	t.Parallel()
	registered := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if keyedMethod(route) {
			registered[route.Method+" "+route.Pattern] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(keyedLoneCRRules)) {
		if !registered[name] {
			t.Errorf("keyedLoneCRRules names %q, which is no mounted keyed route", name)
		}
	}
}

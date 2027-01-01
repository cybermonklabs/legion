package requestkit

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// RouteNames name those of routes that a token may call, as the words that refuse it the others
// do: by its address, and a route with cases with the cases that may reports for their entries. A
// dry run is named only where the token may not make the write that it tries.
func RouteNames(routes []core.ApiRoute, may func(core.ApiRoute) bool) []string {
	var names []string
	for _, route := range routes {
		if name := routeName(route, may, nil); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func routeName(route core.ApiRoute, may func(core.ApiRoute) bool, within func(core.ApiRoute) string) string {
	name := route.Method + " " + route.Pattern
	if !route.HasCases() {
		if may(route) {
			return name
		}
		return ""
	}
	var written, cases []string
	for _, entry := range route.Entries {
		if !may(entry.Route) || entry.DryRun && slices.Contains(written, entry.Name) {
			continue
		}
		words := entry.Name
		if within != nil {
			words += within(entry.Route)
		}
		if entry.DryRun {
			words = "a dry run of " + words
		} else {
			written = append(written, entry.Name)
		}
		cases = append(cases, words)
	}
	if len(cases) == 0 {
		return ""
	}
	return name + " (" + cmp.Or(route.By.Value, "case") + " " + strings.Join(cases, " or ") + ")"
}

//go:build testhooks

package testserver

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// NoteModules prints how many of routes only a module declares.
func NoteModules(what string, routes []core.ApiRouteForTest) []core.ApiRouteForTest {
	held, first := 0, "none"
	for _, route := range routes {
		if route.Ref.NamesOperation() {
			if held == 0 {
				first = route.Method + " " + route.Pattern
			}
			held++
		}
	}
	fmt.Printf("\nMODULES %s: %d of %d routes, first %s\n", what, held, len(routes), first)
	return routes
}

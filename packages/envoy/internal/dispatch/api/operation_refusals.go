package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// operationRefusals are the faults of the composed operations that the composition names beside its own: a
// default that no module may state, and an id in a path of which the policy does not say what it names.
func operationRefusals(composed []core.Route) []string {
	var refused []string
	var operations []core.ApiRoute
	for _, route := range composed {
		if route.Binding != nil {
			facts := route.Binding.Facts()
			refused = append(refused, requestkit.DefaultRefusals(facts.Module, facts.Defaults)...)
			operations = append(operations, route.Route)
		}
	}
	slices.Sort(refused)
	return append(slices.Compact(refused), undecidedIDRoutes(operations)...)
}

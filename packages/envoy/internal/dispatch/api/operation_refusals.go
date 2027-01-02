package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func operationDefaultRefusals(composed []core.Route) []string {
	var refused []string
	for _, route := range composed {
		if route.Binding != nil {
			facts := route.Binding.Facts()
			refused = append(refused, requestkit.DefaultRefusals(facts.Module, facts.Defaults)...)
		}
	}
	slices.Sort(refused)
	return slices.Compact(refused)
}

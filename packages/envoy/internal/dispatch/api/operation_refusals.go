package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// operationRefusals are the faults of the composed operations that the route table's checks do not see:
// a default that no module may state, and an {id} in the path of an operation whose policy does not say
// what it names, which a caller would have to spell in full without the document saying so.
func operationRefusals(composed []core.Route) []string {
	var refused []string
	for _, route := range composed {
		if route.Binding != nil {
			facts := route.Binding.Facts()
			refused = append(refused, requestkit.DefaultRefusals(facts.Module, facts.Defaults)...)
			if facts.Policy.IDs == nil && slices.Contains(routing.PatternWildcards(facts.Ref.Path), "id") {
				refused = append(refused, "module "+facts.Module+" serves "+facts.Ref.Method+" "+facts.Ref.Path+", whose policy does not say what {id} names: state its kind in IDs, or that it is opaque with the reason")
			}
		}
	}
	slices.Sort(refused)
	return slices.Compact(refused)
}

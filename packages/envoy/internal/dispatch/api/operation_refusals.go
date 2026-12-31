package api

import (
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func operationDefaultRefusals(composed []core.Route) []string {
	var refused []string
	for _, route := range composed {
		if route.Binding != nil {
			facts := route.Binding.Facts()
			refused = append(refused, defaultRefusals(facts.Module, facts.Defaults)...)
		}
	}
	slices.Sort(refused)
	return slices.Compact(refused)
}

func statedPolicyFaults(composed []core.Route) []string {
	var faults []string
	for _, route := range composed {
		if route.Binding == nil {
			continue
		}
		stated := reflect.ValueOf(route.Binding.Facts().Policy)
		for _, name := range []string{"ApproveOnly", "ApproveState", "ApproveApprovalAsks", "Delegation", "DelegationState"} {
			if !stated.FieldByName(name).IsZero() {
				faults = append(faults, route.Method()+" "+route.Pattern()+": its policy states "+name)
			}
		}
	}
	return faults
}

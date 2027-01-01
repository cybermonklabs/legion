package asks

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// ApprovePolicyFaults returns one fault for each route of table whose grant to an approve-only token
// that token's gates cannot enforce.
func ApprovePolicyFaults(table []core.ApiRoute) []string {
	var faults []string
	for _, route := range table {
		if fault := approveFault(route); fault != "" {
			faults = append(faults, route.Method+" "+route.Pattern+" "+fault)
		}
	}
	slices.Sort(faults)
	return faults
}

func approveFault(route core.ApiRoute) string {
	states, byState := route.ApproveStates, route.Body.Kind == core.BodyStateUnion
	switch {
	case !route.ApproveOnly && (states != nil || route.ApproveApprovalAsks):
		return "limits what an approve-only token may do there and does not state ApproveOnly"
	case route.ApproveApprovalAsks && route.HidesRow == nil:
		return "holds an approve-only token to approval asks, and names no answer for an ask that the caller may not read"
	case route.ApproveOnly && byState && len(states) == 0:
		return "names no state for an approve-only token, and takes several operations by state, which the grant would all admit"
	case states != nil && !byState:
		return fmt.Sprintf("names the states %s for an approve-only token, and takes no state", strings.Join(states, " and "))
	case states != nil && !route.Decoded():
		return fmt.Sprintf("names the states %s for an approve-only token, and the decoder does not read it, so no state check would hold the token to them", strings.Join(states, " and "))
	}
	for _, state := range states {
		if route.Body.Arms[state] == nil {
			return fmt.Sprintf("names the state %s for an approve-only token, which it does not declare", state)
		}
	}
	return ""
}

package asks

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	takes, byState := statesTaken(route.Body)
	states := route.ApproveStates
	switch {
	case !route.ApproveOnly && (states != nil || route.ApproveApprovalAsks):
		return "limits what an approve-only token may do there and does not state ApproveOnly"
	case route.ApproveOnly && byState && len(states) == 0:
		return "names no state for an approve-only token, and takes several operations by state, which the grant would all admit"
	case states != nil && !byState:
		return fmt.Sprintf("names the states %s for an approve-only token, and takes no state", strings.Join(states, " and "))
	case states != nil && !route.Decoded():
		return fmt.Sprintf("names the states %s for an approve-only token, and the decoder does not read it, so no state check would hold the token to them", strings.Join(states, " and "))
	}
	for _, state := range states {
		if !takes(state) {
			return fmt.Sprintf("names the state %s for an approve-only token, which it does not declare", state)
		}
	}
	return ""
}

// statesTaken says which states a request chooses its operation by, and false where it chooses by none:
// the arms of a union, or the enum of a member state that the body requires.
func statesTaken(body routing.RequestBody) (takes func(state string) bool, byState bool) {
	switch body.Kind {
	case routing.BodyStateUnion:
		return func(state string) bool { return body.Arms[state] != nil }, true
	case routing.BodyJSON:
		typ := reflect.TypeOf(body.Type)
		for typ != nil && typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ == nil || typ.Kind() != reflect.Struct {
			return nil, false
		}
		for _, field := range reflect.VisibleFields(typ) {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			listed := field.Tag.Get("enum")
			if name == "state" && listed != "" && field.Tag.Get("required") == "true" {
				return func(state string) bool { return slices.Contains(strings.Split(listed, ","), state) }, true
			}
		}
	}
	return nil, false
}

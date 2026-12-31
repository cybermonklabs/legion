package core

import (
	"fmt"
	"slices"
	"strings"
)

type approveRoute struct {
	v1            string
	state         string
	approvalsOnly bool
}

// (refuseLimitedToken), so a route added later stays closed to it until its file states
func ApproveList(declared []RegisteredDecl) []approveRoute {
	var list []approveRoute
	for _, declaration := range declared {
		if route := declaration.Decl; route.ApproveOnly {
			list = append(list, approveRoute{v1: route.Method + " " + route.Pattern, state: route.ApproveState, approvalsOnly: route.ApproveApprovalAsks})
		}
	}
	return list
}

func ApplyApprovePolicy(table []ApiRoute, list []approveRoute) []string {
	position := make(map[string]int, len(table))
	for at, route := range table {
		position[route.Method+" "+route.Pattern] = at
	}
	type admission struct {
		states []string
		asks   bool
	}
	var faults []string
	listed := map[string]bool{}
	admitted := map[int]*admission{}
	for at, route := range table {
		name := route.Method + " " + route.Pattern
		if !route.ApproveOnly {
			if route.ApproveStates != nil || route.ApproveApprovalAsks {
				faults = append(faults, name+" narrows an approve-only grant that it does not state")
			}
			continue
		}
		if fault := approveStatesFault(route, route.ApproveStates); fault != "" {
			faults = append(faults, name+" states an approve-only grant, and it "+fault)
			continue
		}
		admitted[at] = &admission{states: slices.Clone(route.ApproveStates), asks: route.ApproveApprovalAsks}
	}
	for _, entry := range list {
		at, mounted := position[entry.v1]
		switch {
		case listed[entry.v1]:
			faults = append(faults, entry.v1+" is listed twice")
			continue
		case !mounted || table[at].Version != ApiV1:
			faults = append(faults, entry.v1+" is no /api/v1 route the table mounts")
			continue
		}
		listed[entry.v1] = true
		next := table[at].Successor
		target := next.Method + " " + VersionPrefix(ApiV2) + next.Pattern
		row, served := position[target]
		if next.Method == "" || next.Deleted || !served {
			faults = append(faults, entry.v1+" has no /api/v2 route of its own for the token to call ("+target+")")
			continue
		}
		var states []string
		if entry.state != "" {
			states = []string{entry.state}
		}
		if fault := approveStatesFault(table[row], states); fault != "" {
			faults = append(faults, fmt.Sprintf("%s grants its successor %s, which %s", entry.v1, target, fault))
			continue
		}
		for _, stamped := range [...]int{at, row} {
			if admitted[stamped] == nil {
				admitted[stamped] = &admission{}
			}
			admitted[stamped].asks = admitted[stamped].asks || entry.approvalsOnly
		}
		if entry.state != "" {
			admitted[row].states = append(admitted[row].states, entry.state)
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		return slices.Compact(faults)
	}
	for row, granted := range admitted {
		slices.Sort(granted.states)
		table[row].ApproveOnly, table[row].ApproveApprovalAsks = true, granted.asks
		table[row].ApproveStates = slices.Compact(granted.states)
	}
	return nil
}

func approveStatesFault(row ApiRoute, states []string) string {
	union := row.Body.Kind == BodyStateUnionForAPI
	switch {
	case len(states) == 0 && union:
		return "takes several operations by state, which a grant that names no state would all admit"
	case len(states) > 0 && !union:
		return fmt.Sprintf("takes no state, so the grant's states %q hold nothing", states)
	case len(states) > 0 && !row.Decoded():
		return fmt.Sprintf("the decoder does not read, so no state check would hold the token to the states %q", states)
	}
	for _, state := range states {
		if row.Body.Arms[state] == nil {
			return "declares no state " + state
		}
	}
	return ""
}

func (d *V2Request) StateOutside(allowed []string) (string, bool) {
	found := false
	for name, raw := range d.Members {
		if !strings.EqualFold(name, "state") {
			continue
		}
		found = true
		if state := MemberValue(raw); !slices.Contains(allowed, state) {
			return state, true
		}
	}
	return "", !found
}

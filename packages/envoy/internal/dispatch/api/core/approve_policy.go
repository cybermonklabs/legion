package core

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		body := table[row].Body
		switch {
		case entry.state == "" && body.Kind == BodyStateUnionForAPI:
			faults = append(faults, entry.v1+" names no state, and its successor "+target+" takes several operations by state, which the list would all admit")
			continue
		case entry.state != "" && body.Kind != BodyStateUnionForAPI:
			faults = append(faults, fmt.Sprintf("%s names the state %s, and its successor %s takes no state", entry.v1, entry.state, target))
			continue
		case entry.state != "" && !table[row].Decoded():
			faults = append(faults, fmt.Sprintf("%s names the state %s, and the decoder does not read its successor %s, so no state check would hold the token to that state", entry.v1, entry.state, target))
			continue
		case entry.state != "" && body.Arms[entry.state] == nil:
			faults = append(faults, fmt.Sprintf("%s names the state %s, which its successor %s does not declare", entry.v1, entry.state, target))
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

func PersonPodDecisionRefusal(why string) string {
	return "this request's credential is a person's pod's token, which acts for its person but is not that person, and " +
		why + ": nothing was recorded"
}

func PersonPodRefusal(credential *model.Credential, decision string) error {
	if credential == nil || !credential.PersonPod {
		return nil
	}
	return Errorf(apicode.PersonPodToken, "%s", PersonPodDecisionRefusal(decision+" is the person's own decision"))
}

func ApproveOnlyAnswerRefusal(approveOnly bool, kind string) error {
	if approveOnly && kind != "approval" {
		return Errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which answers an approval request and no other ask, and this ask is a %s: nothing was recorded", kind)
	}
	return nil
}

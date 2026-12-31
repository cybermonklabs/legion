package access

import (
	"fmt"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func ApplyDelegationPolicy(table []core.ApiRoute, declared []core.RegisteredDecl) []string {
	position := make(map[string]int, len(table))
	answered := map[string]bool{}
	for at, route := range table {
		position[route.Method+" "+route.Pattern] = at
		if !route.Columns && route.Successor.Method != "" {
			answered[route.Successor.Method+" "+core.VersionPrefix(core.ApiV2)+route.Successor.Pattern] = true
		}
	}
	type admission struct {
		operation core.DelegationWriteForAPI
		state     string
		read      bool
	}
	admitted := map[int]admission{}
	listed := map[string]bool{}
	var faults []string
	for _, registered := range declared {
		declaration := registered.Decl
		if declaration.Delegation == "" && declaration.DelegationState == "" && !declaration.DelegationRead {
			continue
		}
		name := declaration.Method + " " + declaration.Pattern
		at, mounted := position[name]
		switch {
		case listed[name]:
			faults = append(faults, name+" is listed twice")
			continue
		case !mounted || table[at].Version != core.ApiV1:
			faults = append(faults, name+" is no /api/v1 route the table mounts")
			continue
		case !declaration.DelegationRead && DelegationMembers(declaration.Delegation) == nil:
			faults = append(faults, name+" names no text answer operation")
			continue
		}
		listed[name] = true
		next := table[at].Successor
		target := next.Method + " " + core.VersionPrefix(core.ApiV2) + next.Pattern
		row, served := position[target]
		if next.Method == "" || next.Deleted || !served || table[row].Version != core.ApiV2 {
			faults = append(faults, name+" has no /api/v2 route of its own for the token to call ("+target+")")
			continue
		}
		state, body := declaration.DelegationState, table[row].Body
		switch {
		case declaration.DelegationRead && (declaration.Delegation != "" || state != "" ||
			declaration.Method != http.MethodPost || table[row].Method != http.MethodPost || table[row].Kind != core.KindComputationForAPI):
			faults = append(faults, name+" mixes a computation read with a write or a non-computation successor")
			continue
		case !table[row].Decoded():
			faults = append(faults, target+" is not read by the body decoder")
			continue
		case state == "" && body.Kind == core.BodyStateUnionForAPI:
			faults = append(faults, name+" names no state for its state-union successor "+target)
			continue
		case state != "" && (body.Kind != core.BodyStateUnionForAPI || body.Arms[state] == nil):
			faults = append(faults, fmt.Sprintf("%s names state %s, which its successor %s does not declare", name, state, target))
			continue
		case state == "" && body.Kind != core.BodyJSONForAPI:
			faults = append(faults, target+" does not read a text answer's JSON body")
			continue
		}
		grant := admission{operation: declaration.Delegation, state: state, read: declaration.DelegationRead}
		if previous, held := admitted[row]; held && previous != grant {
			faults = append(faults, target+" is named by incompatible delegation operations")
			continue
		}
		admitted[at] = admission{operation: declaration.Delegation, read: declaration.DelegationRead}
		admitted[row] = grant
	}
	for _, route := range table {
		if !route.Columns || !route.DelegationRead {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch {
		case route.Method != http.MethodPost || route.Kind != core.KindComputationForAPI:
			faults = append(faults, name+" states a computation read but is no POST computation that stores nothing")
		case answered[name]:
			faults = append(faults, name+" states a computation read that the /api/v1 route file answering for it must declare")
		}
	}
	if len(faults) != 0 {
		slices.Sort(faults)
		return slices.Compact(faults)
	}
	for at, grant := range admitted {
		table[at].Delegation, table[at].DelegationState = grant.operation, grant.state
		table[at].DelegationRead = grant.read
	}
	return nil
}

var (
	delegationCommentMembers      = []string{"body", "actor", "anchor", "reply_to", "reply_to_block", "quote", "occurrence", "ask_id", "turn"}
	delegationCommentReplyMembers = []string{"body", "actor", "target", "attempt", "reply_to_block", "quote", "occurrence"}
	delegationMessageMembers      = []string{"body", "actor", "in_reply_to", "in_reply_to_block", "quote", "occurrence"}
	delegationMessageReplyMembers = []string{"body", "actor", "attempt", "in_reply_to_block", "quote", "occurrence"}
	delegationResolveMembers      = []string{"actor"}
)

func DelegationMembers(operation core.DelegationWriteForAPI) []string {
	switch operation {
	case core.DelegationIssueCommentForAPI, core.DelegationDocumentCommentForAPI:
		return delegationCommentMembers
	case core.DelegationCommentReplyForAPI:
		return delegationCommentReplyMembers
	case core.DelegationIssueMessageForAPI:
		return delegationMessageMembers
	case core.DelegationMessageReplyForAPI:
		return delegationMessageReplyMembers
	case core.DelegationResolveForAPI:
		return delegationResolveMembers
	}
	return nil
}

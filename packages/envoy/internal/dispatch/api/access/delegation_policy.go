package access

import (
	"fmt"

	"net/http"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DelegationPolicyFaults returns one fault for each route of table whose grant to a delegation-only
// token that token's gate cannot enforce. It judges the body of a row alone: an /api/v1 route file
// declares none, and the gate reads that body itself.
func DelegationPolicyFaults(table []core.ApiRoute) []string {
	var faults []string
	for _, route := range table {
		if fault := delegationFault(route); fault != "" {
			faults = append(faults, route.Method+" "+route.Pattern+" "+fault)
		}
	}
	slices.Sort(faults)
	return faults
}

func delegationFault(route core.ApiRoute) string {
	operation, state, body := route.Delegation, route.DelegationState, route.Body
	switch {
	case route.DryRunKey != "":
		return dryRunFault(route)
	case operation == "" && state == "" && !route.DelegationRead:
		return ""
	case route.DelegationRead && (operation != "" || state != ""):
		return "mixes a computation read with a write"
	case route.DelegationRead && (route.Method != http.MethodPost || (route.Kind != routing.KindComputation && !route.StoresNothing)):
		return "states a computation read but is no POST computation that stores nothing"
	case !route.DelegationRead && DelegationMembers(operation) == nil:
		return "names no text answer operation"
	case route.Version == core.ApiV1 && !route.Columns:
		return ""
	case !route.Decoded():
		return "states a delegation grant, and the decoder does not read it"
	case route.DelegationRead:
		return ""
	case state == "" && body.Kind == routing.BodyStateUnion:
		return "names no state for a delegated write, and takes several operations by state"
	case state != "" && (body.Kind != routing.BodyStateUnion || body.Arms[state] == nil):
		return fmt.Sprintf("names the state %s for a delegated write, which it does not declare", state)
	case state == "" && body.Kind != routing.BodyJSON:
		return "does not read a text answer's JSON body"
	}
	return ""
}

func dryRunFault(route core.ApiRoute) string {
	if route.DelegationRead || route.Delegation != "" || route.DelegationState != "" {
		return "states a dry run beside another delegation grant"
	}
	if route.Method == http.MethodGet || route.Kind == routing.KindComputation {
		return "states a dry run and stores nothing without one"
	}
	if !route.Decoded() {
		return "states a dry run, and the decoder does not read it"
	}
	query, err := route.QuerySchema()
	if key, declared := query.Field(route.DryRunKey); err != nil || !declared || query.Type.FieldByIndex(key.Index).Type.Kind() != reflect.Bool {
		return fmt.Sprintf("states a dry run by %s, which is no boolean of its query", route.DryRunKey)
	}
	return ""
}

var (
	delegationCommentMembers      = []string{"body", "actor", "anchor", "reply_to", "reply_to_block", "quote", "occurrence", "ask_id", "turn"}
	delegationPostMembers         = []string{"body", "actor", "issue", "artifact", "reply_to", "reply_to_block", "quote", "occurrence", "ask", "turn", "anchor"}
	delegationCommentReplyMembers = []string{"body", "actor", "target", "attempt", "reply_to_block", "quote", "occurrence"}

	delegationMessageMembers      = []string{"body", "actor", "in_reply_to", "in_reply_to_block", "quote", "occurrence"}
	delegationMessageReplyMembers = []string{"body", "actor", "attempt", "in_reply_to_block", "quote", "occurrence"}
	delegationResolveMembers      = []string{"actor"}
)

func DelegationMembers(operation routing.DelegationWrite) []string {
	switch operation {
	case routing.DelegationComment:
		return delegationPostMembers
	case routing.DelegationIssueComment, routing.DelegationDocumentComment:
		return delegationCommentMembers
	case routing.DelegationCommentReply:
		return delegationCommentReplyMembers
	case routing.DelegationDirectReply:
		return core.DelegationDirectReplyMembers
	case routing.DelegationIssueMessage:
		return delegationMessageMembers
	case routing.DelegationMessageReply:
		return delegationMessageReplyMembers
	case routing.DelegationResolve:
		return delegationResolveMembers
	}
	return nil
}

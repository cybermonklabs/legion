package core

import (
	"fmt"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type DelegationWrite string

const (
	DelegationIssueComment    DelegationWrite = "issue-comment"
	DelegationDocumentComment DelegationWrite = "document-comment"
	DelegationCommentReply    DelegationWrite = "comment-reply"
	DelegationDirectReply     DelegationWrite = "direct-reply"
	DelegationIssueMessage    DelegationWrite = "issue-message"
	DelegationMessageReply    DelegationWrite = "message-reply"
	DelegationResolve         DelegationWrite = "resolve"
)

// DelegationPolicyFaults returns one fault for each route of table whose grant to a delegation-only
// token that token's gate cannot enforce. It judges the body of a row alone: an /api/v1 route file
// declares none, and the gate reads that body itself.
func DelegationPolicyFaults(table []ApiRoute) []string {
	var faults []string
	for _, route := range table {
		if fault := delegationFault(route); fault != "" {
			faults = append(faults, route.Method+" "+route.Pattern+" "+fault)
		}
	}
	slices.Sort(faults)
	return faults
}

func delegationFault(route ApiRoute) string {
	operation, state, body := route.Delegation, route.DelegationState, route.Body
	switch {
	case operation == "" && state == "" && !route.DelegationRead:
		return ""
	case route.DelegationRead && (operation != "" || state != ""):
		return "mixes a computation read with a write"
	case route.DelegationRead && (route.Method != http.MethodPost || (route.Kind != KindComputation && !route.StoresNothing)):
		return "states a computation read but is no POST computation that stores nothing"
	case !route.DelegationRead && DelegationMembers(operation) == nil:
		return "names no text answer operation"
	case route.Version == ApiV1 && !route.Columns:
		return ""
	case !route.Decoded():
		return "states a delegation grant, and the decoder does not read it"
	case route.DelegationRead:
		return ""
	case state == "" && body.Kind == BodyStateUnion:
		return "names no state for a delegated write, and takes several operations by state"
	case state != "" && (body.Kind != BodyStateUnion || body.Arms[state] == nil):
		return fmt.Sprintf("names the state %s for a delegated write, which it does not declare", state)
	case state == "" && body.Kind != BodyJSON:
		return "does not read a text answer's JSON body"
	}
	return ""
}

func DelegatedCaller(r *http.Request) (bool, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return false, ErrNoAdmittedCaller
	}
	return caller.Credential != nil && caller.Credential.Delegated, nil
}

func DelegationRefusal(reason string) *apicode.Refused {
	return Errorf(apicode.DelegationOnlyToken,
		"this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; %s", reason)
}

func OutsideScopeRefusal(callerProject ProjectTie, delegatedWrite bool) *apicode.Refused {
	if delegatedWrite {
		return DelegationRefusal("this write does not resolve within the delegated project")
	}
	return OutsideProjectScopeError(callerProject)
}

var (
	delegationCommentMembers      = []string{"body", "actor", "anchor", "reply_to", "reply_to_block", "quote", "occurrence", "ask_id", "turn"}
	delegationCommentReplyMembers = []string{"body", "actor", "target", "attempt", "reply_to_block", "quote", "occurrence"}
	delegationDirectReplyMembers  = []string{"body", "actor", "attempt", "target", "reply_to_block", "quote", "occurrence"}
	delegationMessageMembers      = []string{"body", "actor", "in_reply_to", "in_reply_to_block", "quote", "occurrence"}
	delegationMessageReplyMembers = []string{"body", "actor", "attempt", "in_reply_to_block", "quote", "occurrence"}
	delegationResolveMembers      = []string{"actor"}
)

func DelegationMembers(operation DelegationWriteForAPI) []string {
	switch operation {
	case DelegationIssueCommentForAPI, DelegationDocumentCommentForAPI:
		return delegationCommentMembers
	case DelegationCommentReplyForAPI:
		return delegationCommentReplyMembers
	case DelegationDirectReplyForAPI:
		return delegationDirectReplyMembers
	case DelegationIssueMessageForAPI:
		return delegationMessageMembers
	case DelegationMessageReplyForAPI:
		return delegationMessageReplyMembers
	case DelegationResolveForAPI:
		return delegationResolveMembers
	}
	return nil
}

package core

import (
	"net/http"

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
	DelegationDirectReplyMembers = []string{"body", "actor", "attempt", "target", "reply_to_block", "quote", "occurrence"}
)

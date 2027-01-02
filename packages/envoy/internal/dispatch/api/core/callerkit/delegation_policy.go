package callerkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

func DelegatedCaller(r *http.Request) (bool, error) {
	caller, _, ok := sightkit.AdmittedCallerOf(r)
	if !ok {
		return false, sightkit.ErrNoAdmittedCaller
	}
	return caller.Credential != nil && caller.Credential.Delegated, nil
}

func DelegationRefusal(reason string) *apicode.Refused {
	return wirekit.Errorf(apicode.DelegationOnlyToken,
		"this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; %s", reason)
}

func OutsideScopeRefusal(callerProject sightkit.ProjectTie, delegatedWrite bool) *apicode.Refused {
	if delegatedWrite {
		return DelegationRefusal("this write does not resolve within the delegated project")
	}
	return sightkit.OutsideProjectScopeError(callerProject)
}

var (
	DelegationDirectReplyMembers = []string{"body", "actor", "attempt", "target", "reply_to_block", "quote", "occurrence"}
)

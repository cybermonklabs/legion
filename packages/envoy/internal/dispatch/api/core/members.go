package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const adminRequiredText = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"

// refusesAllButAnAdmin is the late part of callerAdmin and callerAdminApprove: it admits an
// administrator signed in as themselves, and what the route's rule admits beside them (AdminRule).
// An AdminCodegraphOwner route admits nobody but the release gate where no owner project is set:
// DISPATCH_CODEGRAPH_OWNER_PROJECT unset turns the operator API off. A route whose sight class
// reads no viewer (sightDeployment) has it read here.
func refusesAllButAnAdmin(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
	key := ""
	if route, ok := mountedRoute(r.Context()); ok && route.Caller.Admins == AdminCodegraphOwner {
		if actor.Credential == CodegraphGateCredential {
			return false
		}
		if key = s.Deps.CodegraphOwnerProject; key == "" {
			return true
		}
	}
	viewer, read := ViewerFrom(r.Context())
	if !read {
		var err error
		if _, viewer, read, err = s.RequestViewerOf(r); err != nil {
			return true
		}
	}
	return !read || !s.AdminReaches(r, viewer, key)
}

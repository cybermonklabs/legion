package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const adminRequiredText = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"

func refusesAllButAnAdmin(s *Server, r *http.Request, actor model.Actor, human bool) bool {
	if route, ok := mountedRoute(r.Context()); ok && route.ProjectOf == ProjectPathCodegraphOwner {
		return RefusesWithoutCodegraphOwnerAdmin(s, r, actor, human)
	}
	viewer, read := ViewerFrom(r.Context())
	return !read || !s.AdminReaches(r, viewer, "")
}

package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const adminRequiredText = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"

func refusesAllButAnAdmin(s *Server, r *http.Request, _ model.Actor, _ bool) bool {
	viewer, read := ReadViewerFrom(r.Context())
	return !read || !s.AdminReaches(r, viewer, "")
}

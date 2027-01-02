package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/restores", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Restore a deleted project, as its owner or an administrator (DISPATCH_ADMINS) who sees it, each a full member; " +
			"any other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. Each list, search and Inbox answers as " +
			"before the delete, and writes go through again. A delete has no time limit for its restore. Appends " +
			"project.access_changed with the change restored, naming the caller; for a project that is not deleted it writes " +
			"nothing. Answers the project.",
		Handler:     (&Server{Server: s}).restoreProject,
		GoingExempt: GoingWriteProjectAccess,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: projectV2{}},
		Scope:       routing.ScopeProject,
		ProjectOf:   routing.ProjectPathProject,
		Resource:    "restores", Kind: routing.KindCollection,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, accessNotOwnedRefusal, core.OwnerBusyRefusal},
	}
})

package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Delete the project, as its owner or an administrator (DISPATCH_ADMINS) who sees it, each a full member; any " +
			"other caller who sees the project is 403 PROJECT_OWNER_REQUIRED. Nothing is erased, and the key stays taken. From then " +
			"on no list of several projects, no search and no Inbox names the project or anything in it, and a write to it " +
			"or to anything in it is 409 PROJECT_DELETED, which says who deleted it and when; a second delete is such a write. A read of " +
			"one of its issues or artifacts still answers, with project_deletion. POST /api/v2/projects/{key}/restores " +
			"takes the delete back. While the project's Legion daemon has an address the delete is 409 PROJECT_IN_USE and " +
			"changes nothing. Appends project.access_changed with the change deleted, naming the caller.",
		Handler:     (&Server{Server: s}).deleteProject,
		GoingExempt: GoingWriteProjectAccess,
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Scope:       routing.ScopeProject,
		ProjectOf:   routing.ProjectPathProject,
		Resource:    "projects", Kind: routing.KindItem, Key: "{key}",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, accessNotOwnedRefusal, core.OwnerBusyRefusal,
			projectInUseRefusal, core.ProjectDeletedRefusal,
		},
	}
})

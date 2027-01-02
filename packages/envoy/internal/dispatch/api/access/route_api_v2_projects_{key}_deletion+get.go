package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/deletion", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true,
		Description: "Read what a delete of the project takes out of every list, for the person who is about to delete it: " +
			"issues, unfinished_issues those that are not done, claimed_issues those of them that an agent or a person claimed, " +
			"artifacts beside the issues' own texts, open_asks. legion_address_set is true while the project's Legion daemon " +
			"has an address, and then DELETE /api/v2/projects/{key} is 409 PROJECT_IN_USE. project_deletion, absent for a " +
			"project that is not deleted, is who deleted it and when.",
		Handler:   (&Server{Server: s}).getProjectDeletion,
		Read:      core.ReadNoHistory,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: projectDeletionNumbers{}},
		ProjectOf: routing.ProjectPathProject,
		Resource:  "deletion", Kind: routing.KindSingleton,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
})

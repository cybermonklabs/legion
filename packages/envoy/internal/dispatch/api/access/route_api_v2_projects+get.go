package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Of: "/projects/{key}", Noun: "project", Label: "name"},

		Method: http.MethodGet, Pattern: "/projects", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "List the projects the caller can read, by key: " +
			"open_asks the open asks on its open issues and its documents, gated_steps " +
			"the design-gate steps the Legion deployment that serves it gates, in the order it gates them ([] for " +
			"none), default_repository " + projectDefaultRepositoryText + ", absent for a project with none, " +
			"proven_sessions " + projectProvenSessionsText + ". include=default_assignee adds " +
			"default_assignee, " + projectDefaultAssigneeText + ", which needs the person scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise): the default names a person. limit 1 to 200 (default 50) and offset.",
		Handler:  (&Server{Server: s}).listProjectsV2,
		Resource: "projects", Kind: routing.KindCollection, Key: "{key}",
		Query: projectListV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[projectV2]{}},
		Authorities: []routing.AuthorityRule{{
			Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "include"}, Value: "default_assignee", Scopes: core.V2PersonScope,
		}},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})

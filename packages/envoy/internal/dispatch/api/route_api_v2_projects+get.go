package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.ReadNoHistory,
		Description: "List the projects by key: " +
			"open_asks the open asks on its open issues and its documents, gated_steps " +
			"the design-gate steps the Legion deployment that serves it gates, in the order it gates them ([] for " +
			"none), default_repository " + projectDefaultRepositoryText + ", absent for a project with none, " +
			"proven_sessions " + projectProvenSessionsText + ". include=default_assignee adds " +
			"default_assignee, " + projectDefaultAssigneeText + ", which needs the person scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise): the default names a person. For a limited member, " +
			"default_assignee is omitted unless the member may know that person in the project. " +
			"limit 1 to 200 (default 50) and offset.",
		Handler:  (&server{Server: s}).listProjectsV2,
		Resource: "projects", Kind: core.KindCollectionForAPI, Key: "{key}",
		Query: projectListV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[projectV2]{}},
		Authorities: []core.AuthorityRuleForAPI{{
			Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "include"}, Value: "default_assignee", Scopes: core.V2PersonScope,
		}},
		Refusals: core.ListRefusals(),
	}
})

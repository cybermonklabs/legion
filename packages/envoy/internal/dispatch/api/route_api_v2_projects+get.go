package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory, // The optional default assignee comes from stored project settings.
		Description: "List the projects by key: " +
			"open_asks the open asks on its open issues and its documents, gated_steps " +
			"the design-gate steps the Legion deployment that serves it gates, in the order it gates them ([] for " +
			"none), default_repository " + projectDefaultRepositoryText + ", absent for a project with none, " +
			"proven_sessions " + projectProvenSessionsText + ". rank_order is priority_first (resolved priority, then " +
			"board rank) or board_rank_alone (board rank only). No stored value means priority_first. " +
			"No route writes this setting in this release. Clients also read an older answer without rank_order " +
			"as priority_first. include=default_assignee adds " +
			"default_assignee, " + projectDefaultAssigneeText + ", which needs the person scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise): the default names a person. limit 1 to 200 (default 50) and offset.",
		Handler:  s.listProjectsV2,
		Resource: "projects", Kind: kindCollection, Key: "{key}",
		Query: projectListV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: page[projectV2]{}},
		Authorities: []authorityRule{{
			Where: authorityWhere{In: partQuery, Name: "include"}, Value: "default_assignee", Scopes: v2PersonScope,
		}},
		Refusals: listRefusals(),
	}
})

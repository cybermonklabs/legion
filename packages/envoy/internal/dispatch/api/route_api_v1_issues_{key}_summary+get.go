package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/summary",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "What a reference to an issue shows, read without the full issue: {key, project, title, status, documents}, documents every artifact of the issue in the order the issue read lists them, each {id, slug, name, kind, latest_version, primary}, primary whether the document is the issue's spec; 404 NOT_FOUND for no such issue." +
		" A reference to a spec block names the primary document. The handler queries the issue and its " +
		"artifacts separately. It does not read version history, approvals, children or open asks.",
	Handler:   (*server).getIssueSummary,
	Successor: deletedFor(http.MethodGet, "/issues/{key}"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: issueSummary{}},
})

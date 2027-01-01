package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/collaborators", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/collaborators"),
		Description: "Everyone who worked an issue, running or not, one row each: a person is the " +
			"assignee or anyone who claimed it, posted a comment, message, ask or document version on it or its " +
			"documents, or answered one of its asks, newest first; an agent session " +
			"is such an event's actor that is a session (the Legion daemon's own writer left out), or a session that " +
			"holds or held a role of the issue, as the issue's role holders record it, which adds legion. " +
			"The people come first, then the sessions. Each row carries reasons (assignee, " +
			"claimed, posted, answered) and last_at; no running state. limit 1 to 200 (default 50) and offset; " +
			"legion_registry ok, since the route asks no listener (a server of an earlier release answers " +
			"unavailable when its listener did not answer, the rest still answered). 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueCollaboratorsV2,
		Resource: "collaborators", Kind: core.KindCollectionForAPI,
		Query:       issueCollaboratorsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: issueCollaboratorsV2{}},
		Refusals:    core.ListRefusals(documentkit.IssueMissingRefusal),
		RefusalForm: core.RefusalProblem,
	}
})

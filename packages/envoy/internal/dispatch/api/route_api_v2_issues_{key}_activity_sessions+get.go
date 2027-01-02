package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/activity/sessions", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "Read the agents of one issue inside a window, each with its subagents summed, and one sum over the " +
			"issue's subagents whose agent is not known. project, from and to are required, and to is at most 7 days " +
			"after from; cut, when given, is the instant every figure is read through and must not be after the " +
			"request; role keeps the agents that worked in that role. An agent is a session that Dispatch's record ties " +
			"to the issue (it wrote on the issue before the window's end, holds its claim at the cut and did not " +
			"first write on the issue after the window's end, or held one of its roles inside the " +
			"window, a past holder known from the issue's changes of its role holders, which name one session for " +
			"each role, so that a second session of one role that has since given it up is not), or whose spans " +
			"name the issue with no agent name; a subagent is a session whose spans name " +
			"the issue and an agent, and it counts under the agent its chain of parents reaches. A session the caller " +
			"may not know by name is read as if it did not exist: it is no agent and no subagent, and its work counts " +
			"nowhere. Every figure of work " +
			"comes from spans, which the store keeps once each step has ended. spans_unknown is set, with every " +
			"figure of work null or empty, where the spans could not be read or the deployment reads none. An agent " +
			"of which the store gives no span in the window has every figure of work null or empty beside " +
			"cost_unknown (no_spans), and subagents null, as when the spans could not be read: whether an agent " +
			"of Dispatch's record has a row depends on the caller's access alone, never on what the store shows. " +
			"404 PROJECT_NOT_FOUND for a project the caller does not read; 404 ISSUE_NOT_FOUND for an issue that is not " +
			"one of the project's issues the caller reads.",
		Handler:  (&server{Server: s}).getIssueSessionsActivityV2,
		Resource: "sessions", Kind: routing.KindSingleton,
		Query: IssueSessionsQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: activitytimeline.IssueSessions{},
			NoETag: "Each answer carries observed_at, the request's own clock, and reads the spans stored by then, so two reads a moment apart differ with nothing written between them."},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			core.ValueInvalidRefusal,
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			documentkit.IssueMissingRefusal,
		},
	}
})

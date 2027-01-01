package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/timeline", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory,
		Description: "Read the issue's due date and current close time, plan tasks, their runs, and the pull requests and documents the reader can see. " +
			"The current plan's tasks come first, in plan order, followed by tasks outside the plan in the order of their first run. " +
			"Each task's needs names only tasks of this issue. Done at comes from a standing task pass or a passed merge step of a positional plan. " +
			"A document is an output of a task when a version was written by its session during a run. " +
			"An open pull request awaits its first review when Dispatch reads the repository's reviews and holds no review row or first review time for it. " +
			"Issue-level outputs have no task. An issue without tasks or runs answers with an empty tasks list. 404 ISSUE_NOT_FOUND.",
		Handler: (&Server{Server: s}).getIssueTimeline, Resource: "timeline", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: issueTimeline{},
			NoETag: "Its as_of is the time of the database snapshot taken for each read."},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})

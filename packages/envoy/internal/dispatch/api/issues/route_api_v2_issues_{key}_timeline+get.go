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
		Description: "Read the issue's due date and current close time, its tasks and runs, and the pull requests and documents the reader can see. " +
			"The current plan's tasks come first in plan order, followed by historical work. The visible descendant issues contribute their plan tasks and issue statuses. " +
			"Descendant tasks have task_state_known=false. A need names a visible task in this response, with the issue key and a slash for a need across issues. " +
			"The list holds at most 1000 tasks, with omitted_tasks counting additional visible tasks. Open descendants precede closed ones. " +
			"The child_issues list holds at most 1000 visible descendants reached through visible parents, including issues without plans. " +
			"It lists open issues first and closed issues by newest close time, with key order within ties. omitted_child_issues counts the remaining visible descendants. " +
			"Each child's spans describe its own recorded in_progress, testing and needs_review statuses. A null span list means the optional child history could not be read. " +
			"Completion comes from Legion's recorded pass or completed planned steps with every associated pull request settled and at least one merged when any are associated. " +
			"Hidden pull requests affect the completion decision but contribute no date or output. The issue's plan, spec and verification stay at issue level. " +
			"Estimate history uses visible tasks of the project's newest finished issues. " +
			"An open pull request awaits its first review when Dispatch reads the repository's reviews and holds no review row or first review time for it. 404 ISSUE_NOT_FOUND.",
		Handler: (&Server{Server: s}).getIssueTimeline, Resource: "timeline", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: issueTimeline{},
			NoETag: "Its as_of is the time of the database snapshot taken for each read."},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})

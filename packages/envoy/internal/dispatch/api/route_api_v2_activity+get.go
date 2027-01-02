package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/activity", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "The activity of one project in a window, a row for each issue of the scope. project names the " +
			"project, by the grouping: issue or experiment. by=issue with state=open is the one reader this server " +
			"holds, and every other combination of by, state and view that Dispatch knows, by=experiment among them, " +
			"is 404 NOT_FOUND and reads nothing; a value that is no value of its member is 400 INVALID_INPUT naming " +
			"that member. from and to are RFC 3339 " +
			"times, both required: the window is half-open, from included and to excluded, from before to and at most " +
			activity.MaxWindowText + " long, and a window that breaks one of these is 400 INVALID_INPUT naming the member. " +
			"root=<issue key> takes the issue's tree with the issue itself as the scope, and no root every issue of " +
			"the project. state and view each select the rows, and a request names at most one of the two. " +
			"A project the caller does not read is 404 PROJECT_NOT_FOUND, also when the caller stops reading it during " +
			"the read, with no row of it; a root that is no issue of the project, or one the caller may not see, is " +
			"404 ISSUE_NOT_FOUND with the same words. " +
			"state=open answers every open issue of the scope, each in the first group it fits, in this order: " +
			"late (its due date passed), person (an open ask whose turn is a person's), blocked (a blocker that is " +
			"not done, in a project the caller reads), moving (a record on the issue, on a pull request credited to " +
			"it, or of the agent session that holds its claim within " +
			fmt.Sprintf("%g hours", activity.MovingWithin.Hours()) + " of the cut, unless it is close), close (every " +
			"child issue done, or in testing, review or retro), still (in progress or claimed) and not_started; then " +
			"finished, each issue whose status changed to done in the window. The cut is the earlier of to and the " +
			"request's clock. Each row's open gives its group, its state in a few words with their tone, when it last " +
			"moved, its due date, its open questions for a person and its blockers. The answer's open gives the cut, " +
			"the root, the issues below the root and how many are done, the counts of the scope and of each group, " +
			"the not-started issues by status and the facts the records lack. Every figure comes from Dispatch's own " +
			"records. limit 1 to 200 (default 50) and offset page the rows in the page's order; total counts every " +
			"row, and is null beside total_unknown when an issue may be missing.",
		Handler:  (&server{Server: s}).readActivity,
		Query:    activityQuery{},
		List:     routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit},
		Resource: "activity", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: activity.Page[activity.IssueRow]{},
			NoETag: "Each answer reads its rows as of the request's own clock, so two reads a moment apart differ " +
				"with nothing written between them.",
		},
		Refusals: core.ListRefusals(core.ValueInvalidRefusal, core.ProjectMissingRefusal, documentkit.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.ThingMissing, Code: apicode.NotFound}),
	}
})

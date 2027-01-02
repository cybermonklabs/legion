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
			"project, by the grouping: issue or experiment. by=issue with state=stuck is the one reader this server " +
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
			"state=stuck lists each open issue of the scope that no record moved for " +
			fmt.Sprintf("%g hours", activity.StuckInactivity.Hours()) + " before the cut, the earlier of to and the request's clock, and each " +
			"issue with such a stuck open pull request credited to it: each row's stuck names the issue's own line, " +
			"null when the issue moved, and its stuck pull requests. A line says when the item last moved and by which " +
			"record, what it waits on and who acts next; a time no record gives is null beside an unknown that says why. " +
			"The answer's stuck says the cut, the rule of movement in words, the number of stuck lines of the whole " +
			"list and the facts the records lack. Every figure comes from Dispatch's own records. " +
			"limit 1 to 200 (default 50) and offset page the rows; total counts every row of the scope, and is null " +
			"beside total_unknown when a stuck item may be missing from the list.",
		Handler:  (&server{Server: s}).readActivity,
		Query:    activityQuery{},
		List:     routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit},
		Resource: "activity", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: activity.Page[activity.IssueRow]{},
			NoETag: "Each answer reads its stuck lines as of the request's own clock, so two reads a moment apart differ " +
				"with nothing written between them.",
		},
		Refusals: core.ListRefusals(core.ValueInvalidRefusal, core.ProjectMissingRefusal, documentkit.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.ThingMissing, Code: apicode.NotFound}),
	}
})

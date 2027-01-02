package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/steps", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/steps"),
		Description: "The runs of the steps of the issue's workflow, as the Legion daemon wrote them, task by task - " +
			"the tasks of the issue's newest plan first, in the plan's order, then each other task with a run, in the " +
			"order of its first run - and each task's runs in the order they ran: each " + stepRecordText +
			". " + hiddenRunText + "Each run's plan_document is the plan's {artifact_id, version} in force when it started, or null if no " +
			"plan was in force or it has no document; without a start it is the newest plan of that generation. " +
			"GET /api/v2/issues/{key}/step-tasks reads each task's document, needs and planned steps. A closed issue's " +
			"read too; an issue no step ran on reads []. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssueStepsV2,
		Resource: "steps", Kind: routing.KindCollection, Key: "{id}",
		Query:       issueStepsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.StepRecord]{}},
		Refusals:    core.ListRefusals(documentkit.IssueMissingRefusal),
		RefusalForm: routing.RefusalProblem,
		Going:       goingapi.Declared{Of: "/issues/{key}/steps/{id}", Noun: "step run", Label: "role"},
	}
})

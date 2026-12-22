package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/steps",
	Auth:    authAny,
	Description: "The plan's tasks in order, followed by tasks only runs name. Each planned task includes its document " +
		"{artifact_id, version}, needs (null when not recorded), planned steps with their current states, and every attempt " +
		"in run order. Each run has " + stepRecordText + ". Each run's plan_document " +
		"is the document in force at its start, or the newest one of its generation when it has no start. " +
		"A committed inline view lists the declaring task and its parts, retaining their original runs. A task that " +
		"references a separate workflow names its child in issue and holds that workflow's original tasks in children. " +
		"Inline tasks name their child in view, and parts name their part_of. An issue's own work readiness and pending " +
		"verification are independent fields. An issue with no plan and no run has tasks []; 404 NOT_FOUND for an unknown issue.",
	Handler:   (*server).listIssueSteps,
	Successor: successorIs(http.MethodGet, "/issues/{key}/step-tasks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: model.IssueSteps{}},
})

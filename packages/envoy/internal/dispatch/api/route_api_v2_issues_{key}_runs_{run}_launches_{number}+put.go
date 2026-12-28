package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight:      sightPath,
		OwnerRules: []store.OwnerRule{store.OwnerHoldsWorkflowNode},
		Description: "Bind a launch of a projected step run to a worker session. Only the issue's own proven daemon writes it. " +
			"Send session, the run's positive start ordinal within its step slot, and a fresh binding_id UUID. " +
			"The launch number starts at 1 and increases within a run; start increases across runs of the slot. " +
			"The same binding can be replayed. A superseded, retired or ended launch cannot be restored. A downgrade seal refuses the first bind of that exact launch. Answers {}.",
		Handler: s.putRunLaunch, Resource: "launches", Kind: kindItem, Key: "{run}/{number}",
		Body: requestBody{Kind: bodyJSON, Type: report.Binding{}}, Shape: routeShape{Status: http.StatusOK, Response: struct{}{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal},
	}
})

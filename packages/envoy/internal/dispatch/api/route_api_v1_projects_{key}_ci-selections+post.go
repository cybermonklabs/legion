package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      "/api/v1/projects/{key}/ci-selections",
	Auth:         authAny,
	Description:  "Append a complete selection snapshot: the tested graph's target universe and tags, the selector's reached targets, their explicit not_selected complement and the compared base. The verified GitHub Actions run supplies reporting identity and head; Dispatch validates the tested tree and base using the run's event and default-branch guards. Overlap, duplicates, nonmembers and incomplete complements are refused atomically. The stored bound is 128 selection headers per repository/commit across all configurations. Crossing it refuses the entire batch atomically with 400 CAP_EXCEEDED and leaves a permanent overflow mark that prevents its nonselection rows from authorizing a base. A direct head target report still decides, and retained failures still dominate. Missing reports or lane-held selected targets never authorize a base pass. Conflicting explicit bases are retained and establish no pass. Reports remain append-only on binary rollback.",
	Handler:      (*server).recordCISelection,
	WriteClass:   scopeProject,
	ResultsScope: true,
	Shape:        routeShape{Status: http.StatusCreated, Request: ciSelectionReportInput{}, Response: ciReportStored{}},
})

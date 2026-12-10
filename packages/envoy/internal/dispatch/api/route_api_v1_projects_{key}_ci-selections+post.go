package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      "/api/v1/projects/{key}/ci-selections",
	Auth:         authAny,
	Description:  "Append a complete selection snapshot: the tested graph's target universe and tags, the selector's reached targets, their explicit not_selected complement and the compared base. The verified GitHub Actions run supplies reporting identity and head; Dispatch validates the tested tree and base using the run's event and default-branch guards. Overlap, duplicates, nonmembers, incomplete complements and batches over the named bound are refused atomically. Missing reports or lane-held selected targets never authorize a base pass. Conflicting explicit bases are retained and establish no pass.",
	Handler:      (*server).recordCISelection,
	WriteClass:   scopeProject,
	ResultsScope: true,
	Shape:        routeShape{Status: http.StatusCreated, Request: ciSelectionReportInput{}, Response: ciReportStored{}},
})

package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      "/api/v1/projects/{key}/ci-targets",
	Auth:         authAny,
	Description:  "Append one atomic batch of Bazel target observations. A verified GitHub Actions run supplies repository, head, tested tree, job, run, attempt and check-run identity. The body supplies unit, Bazel configuration, invocation, raw result identities, status, execution kind, graph tags, exact cases and completed Bazel summaries. This route does not read .dispatch/spec and never derives a target verdict from a job conclusion. Contradictory immutable invocation identities and malformed or oversized batches are refused without storing a partial report. Reports remain append-only on binary rollback.",
	Handler:      (*server).recordCITargets,
	WriteClass:   scopeProject,
	ResultsScope: true,
	Shape:        routeShape{Status: http.StatusCreated, Request: ciTargetReportInput{}, Response: ciReportStored{}},
})

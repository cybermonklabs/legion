package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      "/api/v1/projects/{key}/ci-targets",
	Auth:         authAny,
	Description:  fmt.Sprintf("Append one atomic batch of Bazel target observations, on a results-only route beside the YAML-check route, POST /api/v1/projects/{key}/results. A verified GitHub Actions run supplies repository, head, tested tree, job, run, attempt and check-run identity: Dispatch maps the run's check run to its real job through the committed workflow, as that route does, and keeps the tree the run tested. The body supplies unit, Bazel configuration, invocation, every raw (label, configuration, run, shard, attempt) result identity, status, execution kind, graph tags, exact cases and completed Bazel summaries. This route does not read .dispatch/spec and never derives a target verdict from a job conclusion. Contradictory immutable invocation identities and malformed or oversized batches are refused without storing a partial report. The stored bound is %d target rows per repository/commit/target across all jobs, units, configurations, invocations and attempts, identical retries included (citarget.MaxTargetRows, whose comment records the producer inventory it was measured from). Crossing it refuses the entire batch atomically with 400 CAP_EXCEEDED, naming the bound's value and the commit, stores none of its rows, and in the same transaction leaves a permanent overflow mark for every target of the refused batch, not only the full one: that commit supplies neither a target pass nor a base pass for any of those targets. Retained failures still dominate. ", citarget.MaxTargetRows) + ciReportStoreDescription,
	Handler:      (*server).recordCITargets,
	WriteClass:   scopeProject,
	ResultsScope: true,
	Shape:        routeShape{Status: http.StatusCreated, Request: ciTargetReportInput{}, Response: ciReportStored{}},
})

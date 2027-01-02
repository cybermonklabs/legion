//go:build testhooks

package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/speccheckresults"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type IssueChecksV2ForTest = issueChecksV2

const ReasonNoPullRequestForTest = reasonNoPullRequest

const ReasonNoRepositoryForTest = reasonNoRepository

type SpecCheckResultInputForTest = speccheckresults.SpecCheckResultInput

var ValidSpecCheckResultInputForTest = validSpecCheckResultInput

// SpecCheckResultRowForTest is the write of a spec check result as a row of s, for a test of a route with cases:
// the entry of a case is a row, and the server serves this write from its operation.
func SpecCheckResultRowForTest(s *core.Server) core.RouteRow {
	write := speccheckresults.Record
	row := core.RouteFromPolicy(write.Huma.Method, write.Huma.Path, write.Policy, nil,
		routing.RequestBody{Kind: routing.BodyJSON, Type: speccheckresults.SpecCheckResultInput{}}).RouteRow
	row.Description = write.Huma.Description
	row.Shape = core.RouteShape{Status: write.Huma.DefaultStatus, Response: model.SpecCheckResult{}}
	row.Handler = func(w http.ResponseWriter, r *http.Request) {
		server := &Server{Server: s}
		caller, err := admittedResultsToken(r.Context())
		if err != nil {
			server.WriteHandlerError(w, r, err)
			return
		}
		if server.RefuseResultRole(w, r, core.V2BodyBytes(r), nil, "project") {
			return
		}
		result, err := server.recordedSpecCheckResult(r.Context(), r.PathValue("key"), caller.Credential, core.V2Body[speccheckresults.SpecCheckResultInput](r))
		if err != nil {
			server.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusCreated, result)
	}
	return row
}

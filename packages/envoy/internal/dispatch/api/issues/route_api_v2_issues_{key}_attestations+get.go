package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read the issue's named and unnamed attestations, ordered by generation, " +
			"attested task, attesting task, place, lowercase repository and pull request number, unnamed first. " +
			"An unnamed record has null repo and pull_request. Each named pass counts only for the pull request " +
			"whose head it attested. A fail or read from another source at an equal or newer attempt and entry " +
			"supplies the fact under the record's own pull request, including the revoking run's read_head. " +
			"Correcting that run withdraws its revocation. The latest plan of each generation selects evidence by " +
			"task slug and block ID; without task block IDs in the plan only evidence without block IDs is visible. " +
			"An issue with no matching evidence answers []. Closed issues can be read; an unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueAttestations,
		Resource: "attestations", Kind: core.KindReportForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: model.IssueAttestations{}},
		Refusals:    []apicode.Refusal{documentkit.IssueMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})

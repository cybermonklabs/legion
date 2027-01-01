package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: core.OnlyV2ForAPI,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "Read the issue's named and unnamed attestations, ordered by generation, " +
			"attested task, attesting task, place, lowercase repository and pull request number, unnamed first. " +
			"An unnamed record has null repo and pull_request. writer is the agent that wrote the record, or " +
			"Dispatch itself, {kind: system, id: dispatch}, when that agent is of a private project that the " +
			"caller cannot see. Each named pass counts only for the pull request " +
			"whose head it attested. A fail or read from another source at an equal or newer attempt and entry " +
			"supplies the fact under the record's own pull request, including the revoking run's read_head. " +
			"Correcting that run withdraws its revocation. The latest plan of each generation selects evidence by " +
			"task slug and block ID; without task block IDs in the plan only evidence without block IDs is visible. " +
			"An issue with no matching evidence answers []. Closed issues can be read; an unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueAttestations,
		Resource: "attestations", Kind: routing.KindReport,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: model.IssueAttestations{}},
		Refusals:    []apicode.Refusal{documentkit.IssueMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})

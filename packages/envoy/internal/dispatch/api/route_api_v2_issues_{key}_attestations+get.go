package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "Read the issue's named and unnamed attestations on /api/v1 or /api/v2, ordered by generation, " +
			"attested task, attesting task, place, lowercase repository and pull request number, unnamed first. " +
			"An unnamed record has null repo and pull_request. Each named pass counts only for the pull request " +
			"whose head it attested. A fail or read from another source at an equal or newer attempt and entry " +
			"supplies the fact under the record's own pull request, including the revoking run's read_head. " +
			"Correcting that run withdraws its revocation. The latest plan of each generation selects evidence by " +
			"task slug and block ID; without task block IDs in the plan only evidence without block IDs is visible. " +
			"An issue with no matching evidence answers []. Closed issues can be read; an unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueAttestations,
		Resource: "attestations", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: model.IssueAttestations{}},
		Refusals: []apicode.Refusal{issueMissingRefusal},
	}
})

package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AttestationsReadRoute(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Auth: apiroute.AuthAny,
		Sight: apiroute.SightPath,
		Read:  apiroute.ReadNoHistory,
		Description: "Read the issue's named and unnamed attestations on /api/v1 or /api/v2, ordered by generation, " +
			"attested task, attesting task, place, lowercase repository and pull request number, unnamed first. " +
			"An unnamed record has null repo and pull_request. Each named pass counts only for the pull request " +
			"whose head it attested. A fail or read from another source at an equal or newer attempt and entry " +
			"supplies the fact under the record's own pull request, including the revoking run's read_head. " +
			"Correcting that run withdraws its revocation. The latest plan of each generation selects evidence by " +
			"task slug and block ID; without task block IDs in the plan only evidence without block IDs is visible. " +
			"An issue with no matching evidence answers []. Closed issues can be read; an unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  handler,
		Resource: "attestations", Kind: apiroute.KindReport,
		Shape: apiroute.Shape{Status: http.StatusOK, Response: model.IssueAttestations{}},
	}
}

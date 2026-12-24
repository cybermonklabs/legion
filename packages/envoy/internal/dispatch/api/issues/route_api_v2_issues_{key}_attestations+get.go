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
		Description: "Read the issue's attestations in generation, attested task, attesting task and place order. " +
			"The latest registered plan of each generation selects evidence by both task slugs and block IDs. " +
			"Where that plan names no task block IDs or no plan is registered, only evidence without block IDs is visible. " +
			"Served alike at /api/v1 and /api/v2 as {issue, attestations}, including for closed issues. " +
			"An issue with no matching evidence answers []. An unknown issue is 404 ISSUE_NOT_FOUND.",
		Handler:  handler,
		Resource: "attestations", Kind: apiroute.KindReport,
		Shape:    apiroute.Shape{Status: http.StatusOK, Response: model.IssueAttestations{}},
	}
}
